package tgcall

import (
	"context"
	"errors"
)

// Outcome says how the Telegram side of a forwarded call ended.
type Outcome int

const (
	// OutcomeNone means the call is still alive.
	OutcomeNone Outcome = iota
	// OutcomeDeclined means the contact declined the call or was busy.
	OutcomeDeclined
	// OutcomeMissed means the contact did not pick up.
	OutcomeMissed
	// OutcomeRemoteHangup means the contact hung up after talking.
	OutcomeRemoteHangup
	// OutcomeLocalHangup means the forwarder ended the call.
	OutcomeLocalHangup
	// OutcomeFailed means the call could not be set up or lost its
	// connection; the error says why.
	OutcomeFailed
)

func (o Outcome) String() string {
	switch o {
	case OutcomeDeclined:
		return "declined"
	case OutcomeMissed:
		return "missed"
	case OutcomeRemoteHangup:
		return "remote_hangup"
	case OutcomeLocalHangup:
		return "local_hangup"
	case OutcomeFailed:
		return "failed"
	default:
		return "none"
	}
}

// ErrNotReady is returned when a call is asked for while the Telegram account
// is not signed in or the contact is not known yet.
var ErrNotReady = errors.New("Telegram 账号未就绪")

// Telegram is the Telegram account as the forwarder uses it: it rings the
// configured contact and exchanges chat messages with them.
type Telegram interface {
	// Dial rings the contact and returns as soon as the request is sent.
	Dial(ctx context.Context) (Call, error)
	// SendText sends a chat message to the contact.
	SendText(ctx context.Context, text string) error
	// SetTextHandler installs the receiver of the contact's chat messages.
	SetTextHandler(handler func(text string))
}

// Call is one Telegram call to the contact.
type Call interface {
	// Answered is closed when the contact picked up and audio can flow.
	Answered() <-chan struct{}
	// Done is closed when the call is over. Result is valid from then on.
	Done() <-chan struct{}
	Result() (Outcome, error)
	// OnAudio installs the receiver of the contact's voice, in 20 ms frames
	// of 8 kHz PCM.
	OnAudio(handler func(pcm []int16))
	// Send plays one 20 ms frame of 8 kHz PCM to the contact. A nil frame
	// means there is nothing to play for this 20 ms.
	Send(pcm []int16)
	// Hangup ends the call from our side. It is safe to call twice.
	Hangup()
}
