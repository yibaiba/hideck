package volte

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/yibaiba/hideck/internal/phone"
)

type callMedia struct {
	// The bridge pointer stays immutable; Close and SetRemote synchronize inside it.
	bridge   *PCMBridge
	conn     net.PacketConn
	sdp      string
	pcm      PCMPort
	deferred *deferredPCM
}

func (c *Controller) startIncomingMedia(deviceID, callID string) (*callMedia, error) {
	pcm := newDeferredPCM(func(ctx context.Context, format pcmFormat) (PCMPort, error) {
		return c.acquireCallPCM(pcmOpenRequest{ctx: ctx, format: format, deviceID: deviceID, callID: callID})
	})
	if c.host != nil && c.usbFormat != nil {
		pcm.format = c.usbFormat(strings.TrimSpace(c.host.AudioDevice(deviceID)))
	}
	media, err := startCallMedia("", pcm, false)
	if err != nil {
		return nil, err
	}
	media.deferred = pcm
	media.sdp = pcm.format.incomingOffer(media.conn.LocalAddr().(*net.UDPAddr).Port)
	return media, nil
}

func (m *callMedia) currentSDP() string {
	if m.deferred == nil || !m.deferred.active() {
		return m.sdp
	}
	return m.deferred.pcmFormat().offer(m.conn.LocalAddr().(*net.UDPAddr).Port)
}

func (m *callMedia) activate(ctx context.Context, sdp string) error {
	if m.deferred != nil {
		rate, err := phone.NativeAudioRate(sdp)
		if err != nil {
			return err
		}
		return m.deferred.activate(ctx, pcmFormat{wide: rate != pcmuClockRate})
	}
	return nil
}

func (m *callMedia) active() bool {
	return m != nil && (m.deferred == nil || m.deferred.active())
}

func pcmuOfferSDP(port int) string {
	return (pcmFormat{}).offer(port)
}

func rtpPortFromSDP(sdp string) (int, error) {
	for _, raw := range strings.Split(strings.ReplaceAll(sdp, "\r\n", "\n"), "\n") {
		fields := strings.Fields(strings.TrimSpace(raw))
		if len(fields) >= 2 && fields[0] == "m=audio" {
			port, err := strconv.Atoi(fields[1])
			if err != nil || port <= 0 || port > 65535 {
				return 0, fmt.Errorf("volte: SDP audio port %q", fields[1])
			}
			return port, nil
		}
	}
	return 0, fmt.Errorf("volte: SDP has no m=audio")
}

func sdpHasRecvOnly(sdp string) bool {
	return strings.Contains(sdp, "a=recvonly")
}

type nullPCM struct{}

func (nullPCM) ReadFrame() ([]int16, error) {
	return make([]int16, pcmuFrameSamples), nil
}
func (nullPCM) WriteFrame([]int16) error { return nil }
func (nullPCM) Close() error             { return nil }

func startCallMedia(browserSDP string, pcm PCMPort, listenOnly bool) (*callMedia, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil, fmt.Errorf("volte: listen RTP: %w", err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	var remote net.Addr
	if browserPort, err := rtpPortFromSDP(browserSDP); err == nil && browserPort > 0 {
		remote = &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: browserPort}
	}
	if pcm == nil {
		pcm = nullPCM{}
	}
	if sdpHasRecvOnly(browserSDP) {
		listenOnly = true
	}
	bridge := NewPCMBridge(conn, remote, pcm, listenOnly)
	return &callMedia{bridge: bridge, conn: conn, sdp: formatForPCM(pcm).offer(port), pcm: pcm}, nil
}

func (m *callMedia) Close() error {
	if m == nil {
		return nil
	}
	var err error
	if m.bridge != nil {
		err = m.bridge.Close()
	}
	return err
}

type mediaTable struct {
	mu    sync.Mutex
	items map[string]*callMedia
}

func (t *mediaTable) put(id string, media *callMedia) {
	t.mu.Lock()
	if t.items == nil {
		t.items = map[string]*callMedia{}
	}
	if old := t.items[id]; old != nil {
		_ = old.Close()
	}
	t.items[id] = media
	t.mu.Unlock()
}

func (t *mediaTable) take(id string) *callMedia {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := t.items[id]
	delete(t.items, id)
	return m
}

func (t *mediaTable) get(id string) *callMedia {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.items[id]
}

func (t *mediaTable) ensure(id string, create func() (*callMedia, error)) (*callMedia, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if media := t.items[id]; media != nil {
		return media, nil
	}
	media, err := create()
	if err != nil {
		return nil, err
	}
	if t.items == nil {
		t.items = make(map[string]*callMedia)
	}
	t.items[id] = media
	return media, nil
}

func (t *mediaTable) takeIf(id string, owner *callMedia) *callMedia {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.items[id] != owner {
		return nil
	}
	delete(t.items, id)
	return owner
}
