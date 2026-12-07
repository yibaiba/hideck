package device

import (
	"context"
	"testing"
	"time"

	qmiq "github.com/iniwex5/quectel-qmi-go/pkg/qmi"
)

func TestWWANPortNamesIncludeMBIM(t *testing.T) {
	parent, kind := splitWWANPortName("wwan0mbim0")
	if parent != "wwan0" || kind != "mbim" {
		t.Fatalf("PCIe MBIM control was not recognized: parent=%q kind=%q", parent, kind)
	}
}

func TestWWANMBIMAttachmentStillSelectsByVerifiedIMEI(t *testing.T) {
	discovery := backendAttachmentTestDiscovery([]CompatibleModem{
		{ControlPath: "/dev/wwan0mbim0", Mode: "mbim", TransportType: "mbim", IMEI: "111111111111111"},
		{ControlPath: "/dev/wwan1mbim0", Mode: "mbim", TransportType: "mbim", IMEI: "222222222222222"},
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	attachment, err := discovery.Wait(ctx, "222222222222222", "mbim")
	if err != nil || attachment.ControlDevice != "/dev/wwan1mbim0" || attachment.IdentitySource != "mbim" || attachment.ATPort != "" {
		t.Fatalf("control-only attachment bypassed protocol identity: %+v %v", attachment, err)
	}
}

func TestWWANMBIMIdentityNeverUsesATypeMismatchedQMIProbe(t *testing.T) {
	previous := probeIMEIViaQMIFn
	t.Cleanup(func() { probeIMEIViaQMIFn = previous })
	probeIMEIViaQMIFn = func(string, qmiq.ClientOptions) (string, error) {
		t.Error("MBIM control was opened as QMI")
		return "", nil
	}
	device := CompatibleModem{ControlPath: "/dev/wwan0mbim0", Mode: "mbim", TransportType: "mbim"}
	got, imei := EnrichDiscoveredCompatibleModem(device, CompatibleModemEnrichOptions{EnableQMIIMEIProbe: true})
	if got.IMEI != "" || imei != "" {
		t.Fatal("static MBIM discovery invented an identity")
	}
}

func TestWWANMBIMUdevEventMarksControlReady(t *testing.T) {
	event := []byte("ACTION=add\x00SUBSYSTEM=wwan\x00DEVNAME=/dev/wwan0mbim0\x00")
	if !udevEventHasControlPath(event) {
		t.Fatal("late MBIM control enumeration did not trigger a control-ready rescan")
	}
}

func TestControlOnlyMBIMDiscoveryKeysRemainDistinct(t *testing.T) {
	first := CompatibleModem{ControlPath: "/dev/wwan0mbim0", Mode: "mbim", TransportType: "mbim"}
	second := CompatibleModem{ControlPath: "/dev/wwan1mbim0", Mode: "mbim", TransportType: "mbim"}
	if first.DiscoveryKey() == second.DiscoveryKey() {
		t.Fatal("MBIM devices without an AT/USB attachment collapsed into one discovery row")
	}
}

func TestMBIMAttachmentDoesNotRequireAnUnrelatedATPort(t *testing.T) {
	for _, iface := range []string{"wwan0", ""} {
		modem := CompatibleModem{ControlPath: "/dev/wwan0mbim0", NetInterface: iface, Mode: "mbim", TransportType: "mbim"}
		attachment, err := attachmentFromCompatibleModem(modem, "123456789012345", "mbim")
		if err != nil {
			t.Fatalf("MBIM control attachment required AT/data when iface=%q: %v", iface, err)
		}
		if attachment.ATPort != "" || attachment.Interface != iface || attachment.ControlDevice != modem.ControlPath {
			t.Fatalf("MBIM attachment invented an endpoint: %+v", attachment)
		}
	}
	if _, err := attachmentFromCompatibleModem(CompatibleModem{ControlPath: "/dev/wwan0qmi0"}, "123456789012345", "qmi"); err == nil {
		t.Fatal("unrelated QMI completeness requirements changed")
	}
}
