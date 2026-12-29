package device

import (
	"errors"
	"fmt"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/pcsc"
)

var ErrPCSCReaderInUse = errors.New("PC/SC 读卡器已被其他设备占用")

type pcscReaderSelection struct {
	reader  pcsc.Reader
	readers []pcsc.Reader
}

// Claims survive worker unregistration until the backend has closed. A stale
// worker's cleanup removes only that worker's claim, never its replacement's.
func (p *Pool) claimPCSCReaderLocked(worker *Worker, selection pcscReaderSelection) error {
	for owner, claimed := range p.pcscReaderClaims {
		if owner != worker && pcscClaimHolds(owner, claimed, selection) {
			return pcscReaderClaimError(owner.ID, selection.reader)
		}
	}
	for _, owner := range p.workers {
		if owner != worker && resolvedBackendMode(owner.Config) == backend.BackendPCSC &&
			pcscReaderClaimMatches(pcscSelector(owner.Config), selection) {
			return pcscReaderClaimError(owner.ID, selection.reader)
		}
	}
	if p.pcscReaderClaims == nil {
		p.pcscReaderClaims = make(map[*Worker]pcsc.Reader)
	}
	p.pcscReaderClaims[worker] = selection.reader
	return nil
}

func (p *Pool) pcscReaderOwner(selection pcscReaderSelection) *Worker {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for owner, claimed := range p.pcscReaderClaims {
		if pcscClaimHolds(owner, claimed, selection) {
			return owner
		}
	}
	return nil
}

func pcscClaimHolds(owner *Worker, claimed pcsc.Reader, selection pcscReaderSelection) bool {
	return pcscReaderClaimMatches(claimed.Selector(), selection) ||
		pcscReaderClaimMatches(pcscSelector(owner.Config), selection)
}

func pcscReaderClaimMatches(selector pcsc.Selector, selection pcscReaderSelection) bool {
	if reader, ok := pcsc.MatchReader(selection.readers, selector); ok {
		return reader.Selector() == selection.reader.Selector()
	}
	// A renamed, ambiguous slot on the same physical reader is still owned
	// until its worker closes; uncertainty cannot transfer a live claim.
	return selector.UsesUSBPath() && selection.reader.MatchesUSBPath(selector.USBPath)
}

func pcscReaderClaimError(owner string, reader pcsc.Reader) error {
	return fmt.Errorf("%w: reader=%q usb_path=%q owner=%s", ErrPCSCReaderInUse, reader.Name, reader.USBPath, owner)
}

func (p *Pool) releasePCSCReader(worker *Worker) {
	p.mu.Lock()
	delete(p.pcscReaderClaims, worker)
	p.mu.Unlock()
}
