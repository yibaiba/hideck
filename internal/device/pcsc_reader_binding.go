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
		if owner != worker && pcscReaderClaimMatches(claimSelector(claimed, selection.reader), selection) {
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

func (p *Pool) pcscReaderOwner(selection pcscReaderSelection) (*Worker, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for owner, claimed := range p.pcscReaderClaims {
		selector := claimSelector(claimed, selection.reader)
		if !pcscReaderClaimMatches(selector, selection) {
			continue
		}
		// Keep uncertain slots reserved, but only show the cached identity
		// when the original port and slot still resolve to this reader.
		resolved, ok := pcsc.MatchReader(selection.readers, claimed.PreferredSelector())
		if !ok || resolved.Selector() != selection.reader.Selector() {
			return nil, pcscReaderClaimError(owner.ID, selection.reader)
		}
		return owner, nil
	}
	return nil, nil
}

func claimSelector(claimed, current pcsc.Reader) pcsc.Selector {
	if current.StableUSBPath != "" {
		return claimed.PreferredSelector()
	}
	return claimed.Selector()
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
