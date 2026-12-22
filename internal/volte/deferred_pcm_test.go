package volte

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestDeferredPCMWaitsForAClaimAndCloseUnblocksReaders(t *testing.T) {
	pcm := newDeferredPCM(func(context.Context, pcmFormat) (PCMPort, error) {
		t.Error("unclaimed sound card was opened")
		return nil, errors.New("unexpected open")
	})
	read := make(chan error, 1)
	go func() { _, err := pcm.ReadFrame(); read <- err }()
	select {
	case err := <-read:
		t.Fatalf("unclaimed PCM returned a frame/error: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if err := pcm.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-read:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("closed PCM read: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("close did not unblock the unclaimed read")
	}
}

func TestDeferredPCMClosesASoundCardThatOpensAfterRetirement(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	port := &rebindPCM{written: make(chan []int16, 1), closed: make(chan struct{})}
	pcm := newDeferredPCM(func(context.Context, pcmFormat) (PCMPort, error) {
		close(entered)
		<-release
		return port, nil
	})
	activated := make(chan error, 1)
	go func() { activated <- pcm.activate(context.Background(), pcmFormat{}) }()
	<-entered
	if err := pcm.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-activated; !errors.Is(err, net.ErrClosed) {
		t.Fatalf("late activation: %v", err)
	}
	select {
	case <-port.closed:
	default:
		t.Fatal("late-opened PCM leaked")
	}
}

func TestBoundedPCMOpenClosesLateResultsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	port := &rebindPCM{written: make(chan []int16, 1), closed: make(chan struct{})}
	opened := make(chan error, 1)
	go func() {
		_, err := openPCMBounded(ctx, func() (PCMPort, error) {
			close(entered)
			<-release
			return port, nil
		}, time.Second)
		opened <- err
	}()
	<-entered
	cancel()
	if err := <-opened; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled open: %v", err)
	}
	close(release)
	select {
	case <-port.closed:
	case <-time.After(time.Second):
		t.Fatal("canceled open leaked its late sound card")
	}
}
