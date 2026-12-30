package pcsc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
)

const usimAIDPrefix = "A0000000871002"

type Service struct {
	locksMu sync.Mutex
	locks   map[string]*readerGate
	backend Backend
}

func New() *Service { return NewWithBackend(newSystemBackend()) }

func NewWithBackend(backend Backend) *Service {
	return &Service{backend: backend, locks: make(map[string]*readerGate)}
}

func DeviceID(reader Reader) string {
	stable := strings.TrimSpace(reader.USBPath)
	if stable == "" {
		stable = strings.TrimSpace(reader.Name)
	}
	return readerDeviceID(stable)
}

// SlotDeviceID distinguishes slots that share one physical USB path.
func SlotDeviceID(reader Reader) string {
	return readerDeviceID(strings.TrimSpace(reader.USBPath) + "\x00" + strings.TrimSpace(reader.Name))
}

func readerDeviceID(stable string) string {
	digest := sha256.Sum256([]byte(stable))
	return "pcsc-" + hex.EncodeToString(digest[:6])
}

func (service *Service) Readers(ctx context.Context) ([]Reader, error) {
	if service == nil || service.backend == nil {
		return nil, ErrUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return service.backend.Readers(ctx)
}

func selectorLockKey(selector Selector) string {
	if name := strings.TrimSpace(selector.ReaderName); name != "" {
		return "name:" + name
	}
	return "path:" + strings.TrimSpace(selector.USBPath)
}

func canonicalSelector(reader Reader) Selector {
	return reader.PreferredSelector()
}

func (service *Service) resolveSelector(ctx context.Context, selector Selector) (Selector, error) {
	readers, err := service.backend.Readers(ctx)
	if err != nil {
		return Selector{}, err
	}
	reader, ok := MatchReader(readers, selector)
	if !ok {
		return Selector{}, NotFoundError(readers, selector)
	}
	if !reader.CardPresent {
		return Selector{}, ErrNoCard
	}
	return canonicalSelector(reader), nil
}

type readerGate struct {
	token       chan struct{}
	pinMu       sync.RWMutex
	pinFailures map[string]error
}

func newReaderGate() *readerGate {
	gate := &readerGate{token: make(chan struct{}, 1), pinFailures: make(map[string]error)}
	gate.token <- struct{}{}
	return gate
}

func (gate *readerGate) acquire(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-gate.token:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (gate *readerGate) release() { gate.token <- struct{}{} }

func (service *Service) readerLock(selector Selector) *readerGate {
	key := selectorLockKey(selector)
	service.locksMu.Lock()
	defer service.locksMu.Unlock()
	if service.locks == nil {
		service.locks = make(map[string]*readerGate)
	}
	lock := service.locks[key]
	if lock == nil {
		lock = newReaderGate()
		service.locks[key] = lock
	}
	return lock
}

// Session owns the service lock for the whole card transaction. AKA and eSIM
// operations therefore cannot interleave APDUs on the same reader.
type Session struct {
	mu     sync.Mutex
	lock   *readerGate
	card   Card
	closed bool
}

func (service *Service) OpenSession(ctx context.Context, selector Selector) (*Session, error) {
	if service == nil || service.backend == nil {
		return nil, ErrUnavailable
	}
	if err := selector.Validate(); err != nil {
		return nil, err
	}
	resolved, err := service.resolveSelector(ctx, selector)
	if err != nil {
		return nil, err
	}
	lock := service.readerLock(resolved)
	if err := lock.acquire(ctx); err != nil {
		return nil, err
	}
	if ctx != nil && ctx.Err() != nil {
		lock.release()
		return nil, ctx.Err()
	}
	card, err := service.backend.Open(ctx, resolved)
	if err != nil {
		lock.release()
		return nil, err
	}
	return &Session{lock: lock, card: card}, nil
}

func (session *Session) Transmit(ctx context.Context, command []byte) ([]byte, uint16, error) {
	if session == nil {
		return nil, 0, errors.New("pcsc: card session is closed")
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.card == nil || session.closed {
		return nil, 0, errors.New("pcsc: card session is closed")
	}
	return session.card.Transmit(ctx, command)
}

func (session *Session) Close() error { return session.close(false) }

func (session *Session) CloseWithReset() error { return session.close(true) }

func (session *Session) close(reset bool) error {
	if session == nil {
		return nil
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.closed {
		return nil
	}
	session.closed = true
	var err error
	if reset {
		if card, ok := session.card.(resettableCard); ok {
			err = card.CloseWithReset()
		} else {
			err = session.card.Close()
		}
	} else {
		err = session.card.Close()
	}
	session.lock.release()
	return err
}

func (service *Service) Snapshot(ctx context.Context, selector Selector, pin string) (Snapshot, error) {
	readers, err := service.Readers(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	reader, ok := MatchReader(readers, selector)
	if !ok {
		return Snapshot{}, NotFoundError(readers, selector)
	}
	result := Snapshot{Reader: reader}
	if !reader.CardPresent {
		return result, ErrNoCard
	}
	result.Identity, err = service.ReadIdentity(ctx, selector, pin)
	return result, err
}

func (service *Service) ReadIdentity(ctx context.Context, selector Selector, pin string) (Identity, error) {
	session, err := service.OpenSession(ctx, selector)
	if err != nil {
		return Identity{}, err
	}
	defer session.Close()
	return session.readIdentity(ctx, pin)
}

// ReadPublicIdentity reads the ICCID and the operator name, and never sends a PIN.
// When only the operator name cannot be read, the ICCID is returned with the error.
func (service *Service) ReadPublicIdentity(ctx context.Context, selector Selector) (Identity, error) {
	var identity Identity
	session, err := service.OpenSession(ctx, selector)
	if err != nil {
		return identity, err
	}
	defer session.Close()
	if identity.ICCID, err = readICCID(ctx, session.card); err != nil {
		return identity, err
	}
	if _, err = selectUSIM(ctx, session.card); err != nil {
		return identity, err
	}
	identity.SPN, err = readSPN(ctx, session.card)
	return identity, err
}

func requireService(service *Service) error {
	if service == nil || service.backend == nil {
		return ErrUnavailable
	}
	return nil
}

func changedCard(expected, actual string) bool {
	return strings.TrimSpace(expected) != "" && !strings.EqualFold(strings.TrimSpace(expected), actual)
}

func (service *Service) CheckReady(ctx context.Context, selector Selector, expectedICCID, pin string) (string, error) {
	if err := requireService(service); err != nil {
		return "", err
	}
	session, err := service.OpenSession(ctx, selector)
	if err != nil {
		return "", err
	}
	defer session.Close()
	iccid, err := readICCID(ctx, session.card)
	if err != nil {
		return "", err
	}
	if changedCard(expectedICCID, iccid) {
		return "", ErrCardChanged
	}
	aid, err := selectUSIM(ctx, session.card)
	if err != nil {
		return "", err
	}
	request := pinAccessRequest{iccid: iccid, aid: aid, pin: pin, operation: func() error {
		_, readErr := readIMSI(ctx, session.card)
		return readErr
	}}
	if err := session.withPINAccess(ctx, request); err != nil {
		return "", err
	}
	if _, err := selectApplication(ctx, session.card, aid); err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(aid)), nil
}

func statusError(operation string, sw uint16) error {
	if sw == 0x9862 {
		return ErrAKARejected
	}
	return requireStatus(operation, sw, nil)
}

func (service *Service) Authenticate(ctx context.Context, selector Selector, expectedICCID, pin string, challenge AKAChallenge) (AKAResult, error) {
	session, err := service.OpenSession(ctx, selector)
	if err != nil {
		return AKAResult{}, err
	}
	defer session.Close()
	iccid, err := readICCID(ctx, session.card)
	if err != nil {
		return AKAResult{}, err
	}
	if changedCard(expectedICCID, iccid) {
		return AKAResult{}, ErrCardChanged
	}
	aid, err := selectUSIM(ctx, session.card)
	if err != nil {
		return AKAResult{}, err
	}
	if err := session.lock.pinRetryError(iccid); err != nil {
		return AKAResult{}, err
	}
	apdu := []byte{0x00, 0x88, 0x00, 0x81, 0x22, 0x10}
	apdu = append(apdu, challenge.RAND[:]...)
	apdu = append(apdu, 0x10)
	apdu = append(apdu, challenge.AUTN[:]...)
	apdu = append(apdu, 0x00)
	var data []byte
	request := pinAccessRequest{iccid: iccid, aid: aid, pin: pin, operation: func() error {
		var status uint16
		var transportErr error
		data, status, transportErr = session.card.Transmit(ctx, apdu)
		if transportErr != nil {
			return fmt.Errorf("pcsc: USIM authentication transport failed: %w", transportErr)
		}
		return statusError("USIM authentication", status)
	}}
	err = session.withPINAccess(ctx, request)
	if err != nil {
		return AKAResult{}, err
	}
	return parseAKAResponse(data)
}
