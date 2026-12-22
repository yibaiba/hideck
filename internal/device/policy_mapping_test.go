package device

import (
	"errors"
	"strings"
	"testing"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
)

func policyMappingPool(t *testing.T, mapper *dynamicInterfaceMapperStub) (*Pool, *Worker, *fakeController) {
	t.Helper()
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: "8986001111111111111", NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	nc := &fakeController{dataInterface: "qmimux7"}
	w.Pool, w.netOverride = p, nc
	p.dynamicInterfaceMapper = mapper
	return p, w, nc
}

func TestPolicyDataMappingBeforeHostCommit(t *testing.T) {
	var events []string
	mapper := &dynamicInterfaceMapperStub{enabled: true, events: &events}
	p, w, nc := policyMappingPool(t, mapper)
	nc.connectHook = func() { events = append(events, "prepare") }
	nc.commitHook = func() { events = append(events, "commit") }
	res := p.resolveAndApplyPolicy(w, "test")
	if !res.Applied || !nc.connected || strings.Join(events, ",") != "prepare,map-add,commit,map-add" {
		t.Fatalf("result=%+v connected=%v events=%v", res, nc.connected, events)
	}
}

func TestPolicyDataMappingFailureIsReported(t *testing.T) {
	for _, stage := range []struct {
		name       string
		failAt     int
		wantEvents string
	}{
		{"before host config", 1, "map-add,abort"},
		{"after host config", 2, "map-add,commit,map-add,disconnect"},
	} {
		t.Run(stage.name, func(t *testing.T) {
			var events []string
			failure := errors.New("ubus failed")
			mapper := &dynamicInterfaceMapperStub{enabled: true, events: &events, addErr: failure, addErrOnCall: stage.failAt}
			p, w, nc := policyMappingPool(t, mapper)
			nc.abortHook = func() { events = append(events, "abort") }
			nc.disconnectHook = func() { events = append(events, "disconnect") }
			nc.commitHook = func() { events = append(events, "commit") }
			res := p.resolveAndApplyPolicy(w, "test")
			if res.Applied || res.Reason != "data_start_failed" || !errors.Is(res.Err, failure) {
				t.Fatalf("mapping failure lost: %+v", res)
			}
			if nc.connected || strings.Join(events, ",") != stage.wantEvents {
				t.Fatalf("connected=%v events=%v", nc.connected, events)
			}
		})
	}
}

func TestPolicyDataMappingSkipsSuppressedBearer(t *testing.T) {
	mapper := &dynamicInterfaceMapperStub{enabled: true}
	p, w, nc := policyMappingPool(t, mapper)
	nc.connectHook = func() { w.cellularRadioSuppressed.Store(true) }
	p.resolveAndApplyPolicy(w, "test")
	if nc.connected || mapper.addCalls != 0 {
		t.Fatalf("suppressed connection touched netifd: %+v", mapper.adds)
	}
}
