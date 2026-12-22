package device

import (
	"regexp"
	"strings"

	"github.com/yibaiba/hideck/internal/modem"
	"github.com/yibaiba/hideck/pkg/simidentity"
)

// These SIM ranges are shared with other brands. Require a brand name on
// the SIM or its own eSIM profile, and a matching live home network.
// https://help.redpocket.com/how-to-set-up-call-forwarding-on-redpocket-mobile
var (
	redPocketName = regexp.MustCompile(`(?i)^red[ -]?pocket(?:[ -]?mobile)?(?:[ -]+(GSMA|GSMT))?$`)
	redPocketIMSI = regexp.MustCompile(`^310(280|410|240|260)[0-9]{1,9}$`)
)

type RedPocketTemplate struct {
	Network string
	MNC     string
}

// RedPocketVoWiFiTemplate selects the host preset, never a global PLMN override.
func (w *Worker) RedPocketVoWiFiTemplate(status modem.DeviceStatus) RedPocketTemplate {
	imsi := redPocketIMSI.FindStringSubmatch(strings.TrimSpace(status.IMSI))
	if imsi == nil {
		return RedPocketTemplate{}
	}
	iccid := simidentity.CanonicalICCID(status.ICCID)
	network := redPocketSIMNetwork(iccid, imsi[1])
	if network == "" {
		return RedPocketTemplate{}
	}
	match := redPocketName.FindStringSubmatch(strings.TrimSpace(status.NativeSPN))
	if match == nil && w != nil && w.EsimMgr != nil {
		name, _ := w.EsimMgr.CachedProfileNameForICCID(iccid)
		match = redPocketName.FindStringSubmatch(strings.TrimSpace(name))
	}
	if match == nil || (match[1] != "" && !strings.EqualFold(match[1], network)) {
		return RedPocketTemplate{}
	}
	return RedPocketTemplate{Network: network, MNC: imsi[1]}
}

func redPocketSIMNetwork(iccid, mnc string) string {
	const issuerLength = 7
	if len(iccid) <= issuerLength || strings.Trim(iccid, "0123456789") != "" {
		return ""
	}
	switch iccid[:issuerLength] {
	case "8901410", "8901280":
		if mnc == "410" || mnc == "280" {
			return "GSMA"
		}
	case "8901240", "8901260":
		if mnc == "240" || mnc == "260" {
			return "GSMT"
		}
	}
	return ""
}
