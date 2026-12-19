package tgcall

import "testing"

func TestConfigValidation(t *testing.T) {
	valid := Config{Enabled: true, APIID: 12345, APIHash: "abcdef", Target: "@hideck_owner"}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid configuration refused: %v", err)
	}
	if normalized := valid.Normalized(); normalized.RingSeconds != DefaultRingSeconds || normalized.SessionFile != DefaultSessionFile {
		t.Fatalf("defaults not applied: %+v", normalized)
	}
	broken := []Config{
		{Enabled: true, APIHash: "abcdef", Target: "@hideck_owner"},
		{Enabled: true, APIID: 1, Target: "@hideck_owner"},
		{Enabled: true, APIID: 1, APIHash: "x"},
		{APIID: -1},
		{RingSeconds: 5},
		{RingSeconds: 600},
		{Proxy: "http://127.0.0.1:8080"},
		{Proxy: "socks5://127.0.0.1"},
		{Target: "not a target"},
		{Target: "@ab"},
		{Target: "+12"},
		{MediaPort: 80},
		{MediaPort: 70000},
	}
	for _, config := range broken {
		if err := config.Validate(); err == nil {
			t.Errorf("configuration %+v must be refused", config)
		}
	}
	// A disabled forwarder may be saved half-filled.
	if err := (Config{APIID: 1, APIHash: "x"}).Validate(); err != nil {
		t.Fatalf("partial disabled configuration refused: %v", err)
	}
	// Dialing out needs the account and the contact just like forwarding.
	if err := (Config{DialEnabled: true, APIID: 1, APIHash: "x"}).Validate(); err == nil {
		t.Fatal("dialing without a contact must be refused")
	}
	if err := (Config{DialEnabled: true, Target: "@hideck_owner"}).Validate(); err == nil {
		t.Fatal("dialing without credentials must be refused")
	}
	dialOnly := Config{DialEnabled: true, APIID: 1, APIHash: "x", Target: "@hideck_owner", DialDevice: " dev-1 "}
	if err := dialOnly.Validate(); err != nil {
		t.Fatalf("dialing without forwarding refused: %v", err)
	}
	if dialOnly.Forwards("dev-1", false) {
		t.Fatal("dialing alone must not forward incoming calls")
	}
	if device := dialOnly.Normalized().DialDevice; device != "dev-1" {
		t.Fatalf("dial device = %q", device)
	}
	// Dialing needs a device, and the simulated one needs simulated calls on.
	noDevice := dialOnly
	noDevice.DialDevice = " "
	if err := noDevice.Validate(); err == nil {
		t.Fatal("dialing without a device must be refused")
	}
	simulated := dialOnly
	simulated.DialDevice = "sim"
	if err := simulated.Validate(); err == nil {
		t.Fatal("dialing on the simulated device must need simulated calls switched on")
	}
	simulated.SimulationEnabled = true
	if err := simulated.Validate(); err != nil {
		t.Fatalf("dialing on the simulated device refused: %v", err)
	}
	// With dialing off the device does not matter.
	if err := (Config{APIID: 1, APIHash: "x", DialDevice: "sim"}).Validate(); err != nil {
		t.Fatalf("an unused simulated dial device refused: %v", err)
	}
}

func TestTargetForms(t *testing.T) {
	accepted := map[string]targetKind{
		"@hideck_owner":             targetUsername,
		"https://t.me/hideck_owner": targetUsername,
		"t.me/hideck_owner":         targetUsername,
		"+86 138-0013-8000":         targetPhone,
		"123456789":                 targetUserID,
	}
	for raw, kind := range accepted {
		parsed, err := parseTarget(raw)
		if err != nil || parsed.kind != kind {
			t.Errorf("parseTarget(%q) = %+v, %v; want kind %d", raw, parsed, err, kind)
		}
	}
	if parsed, _ := parseTarget("+86 138-0013-8000"); parsed.phone != "8613800138000" {
		t.Errorf("phone target normalised to %q", parsed.phone)
	}
	if parsed, _ := parseTarget("https://t.me/hideck_owner"); parsed.username != "hideck_owner" {
		t.Errorf("username target normalised to %q", parsed.username)
	}
}

func TestForwardingFollowsTheDeviceList(t *testing.T) {
	all := Config{Enabled: true}
	if !all.Forwards("dev-1", false) {
		t.Fatal("an empty device list forwards every device")
	}
	some := Config{Enabled: true, Devices: []string{"dev-1"}}
	if !some.Forwards("dev-1", false) || some.Forwards("dev-2", false) {
		t.Fatal("the device list must limit forwarding")
	}
	if !some.Forwards("sim", true) {
		t.Fatal("simulated calls are always forwarded when the forwarder is on")
	}
	if (Config{Devices: []string{"dev-1"}}).Forwards("dev-1", true) {
		t.Fatal("a disabled forwarder forwards nothing")
	}
}
