package volte

import (
	"context"
	"errors"
	"testing"
)

// hideck#132 round 2: a request gone stale during the LTE wait configures
// nothing on the modem after it.
func TestEnableRechecksRequestAfterLTEWait(t *testing.T) {
	m := newFakeModem()
	c := NewControllerWithBackup(m, t.TempDir())
	stale := errors.New("policy saved meanwhile")
	var checks int
	err := c.EnableChecked(context.Background(), EnableRequest{DeviceID: "wwan1", Validate: func() error {
		checks++
		if checks > 1 {
			return stale
		}
		return nil
	}})
	if !errors.Is(err, stale) || checks != 2 {
		t.Fatalf("err = %v after %d checks; want the second check after the LTE wait to refuse", err, checks)
	}
	// round 3: the stale request fails nothing; whoever made it stale decides next.
	if st := c.Status("wwan1"); st.Phase == PhaseFailed || st.LastError != "" {
		t.Fatalf("status = %+v; want no failure recorded for a stale request", st)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if last := m.Commands[len(m.Commands)-1]; last != CEREGQueryCommand() || m.EnsureCount != 0 {
		t.Fatalf("last command %q, IMS ensures %d; want nothing after the LTE query", last, m.EnsureCount)
	}
}
