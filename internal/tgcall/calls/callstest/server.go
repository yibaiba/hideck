// Package callstest is an in-memory stand-in for the part of Telegram that a
// 1:1 call needs: the Diffie-Hellman parameters, the call requests and the
// relay of signaling packets between the two accounts. It lets two call
// clients run a whole call against each other without a network.
package callstest

import (
	"context"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
)

// rfc3526Prime2048 is the 2048-bit MODP group of RFC 3526, a safe prime that
// passes the checks Telegram clients run on a call's DH group with g = 2.
const rfc3526Prime2048 = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1" +
	"29024E088A67CC74020BBEA63B139B22514A08798E3404DD" +
	"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245" +
	"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED" +
	"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE45B3D" +
	"C2007CB8A163BF0598DA48361C55D39A69163FA8FD24CF5F" +
	"83655D23DCA3AD961C62F356208552BB9ED529077096966D" +
	"670C354E4ABC9804F1746C08CA18217C32905E462E36CE3B" +
	"E39E772C180E86039B2783A2EC07A28FB5C55DF06F4C52C9" +
	"DE2BCBF6955817183995497CEA956AE515D2261898FA0510" +
	"15728E5A8AACAA68FFFFFFFFFFFFFFFF"

// Server relays calls between the accounts registered on it.
type Server struct {
	mu       sync.Mutex
	accounts map[int64]*account
	calls    map[int64]*call
	nextID   int64
	// P2PDenied makes the server report that the callee's privacy settings
	// forbid a direct connection.
	P2PDenied bool
	// Silent makes the callee's devices never report that they ring.
	Silent bool
	// HoldRequest delays the answer to a call request, so that updates
	// about the new call reach the caller before the answer does.
	HoldRequest time.Duration
	// LoseSignals is how many signaling packets of each account the server
	// drops first, as a client does that is not ready for them yet.
	LoseSignals int
	lost        map[int64]int
}

type account struct {
	userID  int64
	updates chan tg.UpdateClass
}

type call struct {
	id, accessHash     int64
	admin, participant int64
	gAHash, gB         []byte
	protocol           tg.PhoneCallProtocol
	discarded          bool
}

// Discard is one phone.discardCall the server saw.
type Discard struct {
	CallID int64
	From   int64
	Reason tg.PhoneCallDiscardReasonClass
}

// NewServer returns an empty server.
func NewServer() *Server {
	return &Server{
		accounts: make(map[int64]*account), calls: make(map[int64]*call), lost: make(map[int64]int), nextID: 1000,
	}
}

// Account registers a user and returns its API connection. deliver receives
// the user's updates, one at a time and in order. Stop it with the context.
func (s *Server) Account(ctx context.Context, userID int64, deliver func(tg.UpdateClass)) tg.Invoker {
	registered := &account{userID: userID, updates: make(chan tg.UpdateClass, 256)}
	s.mu.Lock()
	s.accounts[userID] = registered
	s.mu.Unlock()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case update := <-registered.updates:
				deliver(update)
			}
		}
	}()
	return invoker{server: s, userID: userID}
}

// EndCall ends a call from the server side, as Telegram does when nobody
// answers in time.
func (s *Server) EndCall(callID int64, reason tg.PhoneCallDiscardReasonClass) {
	s.mu.Lock()
	current := s.calls[callID]
	if current == nil || current.discarded {
		s.mu.Unlock()
		return
	}
	current.discarded = true
	admin, participant := current.admin, current.participant
	s.mu.Unlock()
	update := &tg.UpdatePhoneCall{PhoneCall: &tg.PhoneCallDiscarded{ID: callID, Reason: reason}}
	s.push(admin, update)
	s.push(participant, update)
}

// ActiveCalls lists the IDs of the calls nobody ended yet.
func (s *Server) ActiveCalls() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []int64
	for id, current := range s.calls {
		if !current.discarded {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Server) push(userID int64, update tg.UpdateClass) {
	s.mu.Lock()
	target := s.accounts[userID]
	s.mu.Unlock()
	if target == nil {
		return
	}
	select {
	case target.updates <- update:
	default:
	}
}

type invoker struct {
	server *Server
	userID int64
}

// Invoke answers the requests of one account.
func (i invoker) Invoke(_ context.Context, input bin.Encoder, output bin.Decoder) error {
	s := i.server
	switch request := input.(type) {
	case *tg.MessagesGetDhConfigRequest:
		prime, _ := new(big.Int).SetString(rfc3526Prime2048, 16)
		return assign(output, &tg.MessagesDhConfigBox{DhConfig: &tg.MessagesDhConfig{
			G: 2, P: prime.Bytes(), Version: 1, Random: make([]byte, request.RandomLength),
		}})
	case *tg.PhoneRequestCallRequest:
		return s.requestCall(i.userID, request, output)
	case *tg.PhoneAcceptCallRequest:
		return s.acceptCall(i.userID, request, output)
	case *tg.PhoneConfirmCallRequest:
		return s.confirmCall(i.userID, request, output)
	case *tg.PhoneSendSignalingDataRequest:
		return s.relaySignal(i.userID, request, output)
	case *tg.PhoneDiscardCallRequest:
		return s.discardCall(i.userID, request, output)
	case *tg.PhoneReceivedCallRequest:
		return assign(output, &tg.BoolBox{Bool: &tg.BoolTrue{}})
	default:
		return fmt.Errorf("callstest: unsupported request %T", input)
	}
}

func (s *Server) requestCall(from int64, request *tg.PhoneRequestCallRequest, output bin.Decoder) error {
	user, ok := request.UserID.(*tg.InputUser)
	if !ok {
		return fmt.Errorf("callstest: unsupported callee %T", request.UserID)
	}
	s.mu.Lock()
	if s.accounts[user.UserID] == nil {
		s.mu.Unlock()
		return fmt.Errorf("callstest: user %d is not registered", user.UserID)
	}
	s.nextID++
	created := &call{
		id: s.nextID, accessHash: s.nextID * 7, admin: from, participant: user.UserID,
		gAHash: request.GAHash, protocol: request.Protocol,
	}
	s.calls[created.id] = created
	silent, hold := s.Silent, s.HoldRequest
	// The callee may accept, and change the call, before this request returns.
	id, accessHash, protocol := created.id, created.accessHash, created.protocol
	s.mu.Unlock()
	defer time.Sleep(hold)

	s.push(user.UserID, &tg.UpdatePhoneCall{PhoneCall: &tg.PhoneCallRequested{
		ID: id, AccessHash: accessHash, AdminID: from, ParticipantID: user.UserID,
		GAHash: request.GAHash, Protocol: protocol, Date: int(time.Now().Unix()),
	}})
	if !silent {
		s.push(from, &tg.UpdatePhoneCall{PhoneCall: &tg.PhoneCallWaiting{
			ID: id, AccessHash: accessHash, AdminID: from, ParticipantID: user.UserID,
			Protocol: protocol, ReceiveDate: int(time.Now().Unix()),
		}})
	}
	return assign(output, &tg.PhonePhoneCall{PhoneCall: &tg.PhoneCallWaiting{
		ID: id, AccessHash: accessHash, AdminID: from, ParticipantID: user.UserID, Protocol: protocol,
	}})
}

// lookup returns a copy of a live call, so the caller reads it without the lock.
func (s *Server) lookup(peer tg.InputPhoneCall) (call, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.calls[peer.ID]
	if current == nil || current.accessHash != peer.AccessHash {
		return call{}, fmt.Errorf("callstest: CALL_PEER_INVALID")
	}
	if current.discarded {
		return call{}, fmt.Errorf("callstest: CALL_ALREADY_DECLINED")
	}
	return *current, nil
}

func (s *Server) acceptCall(from int64, request *tg.PhoneAcceptCallRequest, output bin.Decoder) error {
	current, err := s.lookup(request.Peer)
	if err != nil {
		return err
	}
	if current.participant != from {
		return fmt.Errorf("callstest: only the callee accepts a call")
	}
	protocol := current.protocol
	protocol.LibraryVersions = shared(protocol.LibraryVersions, request.Protocol.LibraryVersions)
	s.mu.Lock()
	if stored := s.calls[current.id]; stored != nil {
		stored.gB, stored.protocol = request.GB, protocol
	}
	s.mu.Unlock()
	s.push(current.admin, &tg.UpdatePhoneCall{PhoneCall: &tg.PhoneCallAccepted{
		ID: current.id, AccessHash: current.accessHash, AdminID: current.admin, ParticipantID: current.participant,
		GB: request.GB, Protocol: protocol,
	}})
	return assign(output, &tg.PhonePhoneCall{PhoneCall: &tg.PhoneCallWaiting{
		ID: current.id, AccessHash: current.accessHash, AdminID: current.admin, ParticipantID: current.participant,
		Protocol: protocol,
	}})
}

func (s *Server) confirmCall(from int64, request *tg.PhoneConfirmCallRequest, output bin.Decoder) error {
	current, err := s.lookup(request.Peer)
	if err != nil {
		return err
	}
	if current.admin != from {
		return fmt.Errorf("callstest: only the caller confirms a call")
	}
	s.mu.Lock()
	p2p := !s.P2PDenied
	s.mu.Unlock()
	established := func(gAOrB []byte) *tg.PhoneCall {
		return &tg.PhoneCall{
			ID: current.id, AccessHash: current.accessHash, AdminID: current.admin, ParticipantID: current.participant,
			GAOrB: gAOrB, KeyFingerprint: request.KeyFingerprint, Protocol: current.protocol, P2PAllowed: p2p,
			StartDate: int(time.Now().Unix()),
		}
	}
	s.push(current.participant, &tg.UpdatePhoneCall{PhoneCall: established(request.GA)})
	return assign(output, &tg.PhonePhoneCall{PhoneCall: established(current.gB)})
}

func (s *Server) relaySignal(from int64, request *tg.PhoneSendSignalingDataRequest, output bin.Decoder) error {
	current, err := s.lookup(request.Peer)
	if err != nil {
		return err
	}
	to := current.admin
	if from == current.admin {
		to = current.participant
	}
	s.mu.Lock()
	lose := s.lost[from] < s.LoseSignals
	if lose {
		s.lost[from]++
	}
	s.mu.Unlock()
	if lose {
		// Telegram accepted the packet; the peer never saw it.
		return assign(output, &tg.BoolBox{Bool: &tg.BoolTrue{}})
	}
	s.push(to, &tg.UpdatePhoneCallSignalingData{PhoneCallID: current.id, Data: append([]byte(nil), request.Data...)})
	return assign(output, &tg.BoolBox{Bool: &tg.BoolTrue{}})
}

func (s *Server) discardCall(_ int64, request *tg.PhoneDiscardCallRequest, output bin.Decoder) error {
	s.mu.Lock()
	current := s.calls[request.Peer.ID]
	s.mu.Unlock()
	if current == nil {
		return fmt.Errorf("callstest: CALL_PEER_INVALID")
	}
	s.EndCall(current.id, request.Reason)
	return assign(output, &tg.UpdatesBox{Updates: &tg.Updates{}})
}

func shared(first, second []string) []string {
	known := make(map[string]struct{}, len(second))
	for _, value := range second {
		known[value] = struct{}{}
	}
	var result []string
	for _, value := range first {
		if _, ok := known[value]; ok {
			result = append(result, value)
		}
	}
	return result
}

// assign copies a prepared result into the decoder the API client passed.
func assign(output bin.Decoder, value any) error {
	switch target := output.(type) {
	case *tg.MessagesDhConfigBox:
		*target = *value.(*tg.MessagesDhConfigBox)
	case *tg.PhonePhoneCall:
		*target = *value.(*tg.PhonePhoneCall)
	case *tg.BoolBox:
		*target = *value.(*tg.BoolBox)
	case *tg.UpdatesBox:
		*target = *value.(*tg.UpdatesBox)
	default:
		return fmt.Errorf("callstest: unsupported result %T", output)
	}
	return nil
}
