package volte

import (
	"context"
	"errors"
	"net"
	"sync"
)

// SDP and its RTP socket can exist while ringing without owning the sound card.
// Only an explicit media claim activates PCM; reads wait rather than emit audio.
type deferredPCM struct {
	format    pcmFormat
	open      func(context.Context, pcmFormat) (PCMPort, error)
	startMu   sync.Mutex
	mu        sync.Mutex
	pcm       PCMPort
	ready     chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
	closeErr  error
	cancel    context.CancelFunc
}

func (p *deferredPCM) pcmFormat() pcmFormat {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pcm != nil {
		return formatForPCM(p.pcm)
	}
	return p.format
}

func newDeferredPCM(open func(context.Context, pcmFormat) (PCMPort, error)) *deferredPCM {
	return &deferredPCM{open: open, ready: make(chan struct{}), closed: make(chan struct{})}
}

func (p *deferredPCM) activate(ctx context.Context, selected pcmFormat) error {
	p.startMu.Lock()
	defer p.startMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	select {
	case <-p.closed:
		p.mu.Unlock()
		return net.ErrClosed
	default:
	}
	if p.pcm != nil {
		active := formatForPCM(p.pcm)
		p.mu.Unlock()
		if active != selected {
			return errors.New("volte: active PCM format differs from the requested media")
		}
		return nil
	}
	if selected.wide && !p.format.wide {
		p.mu.Unlock()
		return errors.New("volte: sound card did not offer wideband PCM")
	}
	openCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.mu.Unlock()
	defer cancel()
	pcm, err := p.open(openCtx, selected)
	if err != nil {
		if pcm != nil {
			return errors.Join(err, pcm.Close())
		}
		return err
	}
	if pcm == nil {
		return errors.New("volte: sound card opener returned no PCM")
	}
	if selected != formatForPCM(pcm) {
		return errors.Join(errors.New("volte: USB sound card rate changed while ringing"), pcm.Close())
	}
	return p.finishActivation(openCtx, pcm)
}

func (p *deferredPCM) finishActivation(ctx context.Context, pcm PCMPort) error {
	p.mu.Lock()
	select {
	case <-p.closed:
		p.mu.Unlock()
		return errors.Join(net.ErrClosed, pcm.Close())
	default:
	}
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return errors.Join(err, pcm.Close())
	}
	p.pcm = pcm
	close(p.ready)
	p.mu.Unlock()
	return nil
}

func (p *deferredPCM) port() (PCMPort, error) {
	select {
	case <-p.closed:
		return nil, net.ErrClosed
	case <-p.ready:
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.pcm, nil
	}
}

func (p *deferredPCM) ReadFrame() ([]int16, error) {
	pcm, err := p.port()
	if err != nil {
		return nil, err
	}
	return pcm.ReadFrame()
}

func (p *deferredPCM) WriteFrame(frame []int16) error {
	pcm, err := p.port()
	if err != nil {
		return err
	}
	return pcm.WriteFrame(frame)
}

func (p *deferredPCM) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		close(p.closed)
		pcm := p.pcm
		cancel := p.cancel
		p.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if pcm != nil {
			p.closeErr = pcm.Close()
		}
	})
	return p.closeErr
}

func (p *deferredPCM) active() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pcm != nil
}

func (p *deferredPCM) pcmDiagnostics() pcmDiagnostics {
	p.mu.Lock()
	pcm := p.pcm
	p.mu.Unlock()
	return diagnosticsForPCM(pcm)
}
