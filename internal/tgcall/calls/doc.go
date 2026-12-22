// Package calls implements Telegram 1:1 voice calls (the tgcalls "V2"
// signaling protocol) on top of the gotd/td MTProto client, audio only.
//
// A call has two halves:
//
//   - Signaling over MTProto: the Diffie-Hellman key exchange
//     (phone.requestCall / acceptCall / confirmCall) and the encrypted control
//     channel (phone.sendSignalingData / updatePhoneCallSignalingData) that
//     carries ICE credentials, candidates and the channel negotiation.
//   - Media over a direct ICE/DTLS/SRTP connection built with pion/webrtc.
//     Opus encoding is left to the caller: outgoing audio is written as RTP to
//     Conn.AudioTrack, incoming audio arrives through Conn.OnAudioTrack.
//
// # Origin
//
// This package started as a copy of github.com/gotd/td/telegram/calls
// (v0.180.0, MIT License, Copyright (c) 2020 Aleksandr Razumov); its license
// is kept in LICENSE.gotd. The key exchange and the signaling encryption
// follow that code. What changed:
//
//   - The media transport is one pion PeerConnection set up from SDP built
//     from the signaling messages, instead of a separate ICE gatherer, ICE
//     transport and DTLS transport.
//   - Channel negotiation follows what Telegram clients do: an offer lists the
//     sender's own channels, the answer repeats the offered SSRCs with the
//     accepted codecs, the caller offers first and the callee offers after
//     answering. The original answered an offer with its own SSRCs, which a
//     Telegram client does not accept as an answer, so it never starts
//     sending audio.
//   - Signaling messages the peer has not acknowledged are sent again, and a
//     message repeated inside a later packet is delivered once.
//   - Updates and signaling that arrive before the call is known are kept and
//     replayed, so a contact who answers at once is not lost.
//   - Calls are audio only: no video channel is offered and the media state
//     says the camera is off, so the peer does not switch to its video layout.
//   - A call is addressed by its ID: updates of another call cannot end it.
//   - Calls are placed with Client.Dial and ended with an EndReason. The
//     caller learns when the peer's device rings, why a call ended, and can
//     end a call that still rings.
//   - A fixed UDP port can be set so the port can be forwarded on a router,
//     and only relays are used when Telegram does not allow peer-to-peer for
//     the call.
//
// # Limits
//
// Connectivity uses direct candidates and the standard STUN/TURN servers
// Telegram lists for the call. Telegram's own "reflector" relays use a custom
// protocol that is not implemented, so a call between two networks that allow
// neither a direct path nor standard TURN does not connect.
//
// Only library versions that select the V2 signaling protocol are advertised.
// V3 (gzip and SCTP-tunnelled signaling) is not implemented.
package calls
