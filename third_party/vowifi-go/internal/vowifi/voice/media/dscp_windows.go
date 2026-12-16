package media

import (
	"errors"
	"fmt"
)

// setSocketDSCP reports DSCP marking as unsupported. Winsock documents IP_TOS
// as "do not use", pointing to the QoS API, and its IPv6 option table lists no
// settable IPV6_TCLASS; this code does not use the QoS API.
func setSocketDSCP(_ uintptr, dscp int) error {
	return fmt.Errorf("DSCP %d is not supported on windows without the QoS API: %w", dscp, errors.ErrUnsupported)
}
