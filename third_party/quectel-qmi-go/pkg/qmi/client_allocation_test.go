package qmi

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// 超时后不能在同一条通道上重试：请求可能仍在模组侧排队，迟到的应答会被配给
// 下一笔事务，CTL 从此错位（见 allocationRetryOnSameChannel）。
func TestAllocationRetryOnSameChannel(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"timeout error", &TimeoutError{Operation: "CTL_GET_CLIENT_ID"}, false},
		{"wrapped timeout error", fmt.Errorf("send: %w", &TimeoutError{Operation: "CTL_GET_CLIENT_ID"}), false},
		{"context deadline exceeded", context.DeadlineExceeded, false},
		{"wrapped context deadline exceeded", fmt.Errorf("allocate: %w", context.DeadlineExceeded), false},
		{"write error retries", errors.New("write: broken pipe"), true},
		{"device not ready retries", &QMIError{Service: ServiceControl, ErrorCode: QMIErrDeviceNotReady}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := allocationRetryOnSameChannel(tc.err); got != tc.want {
				t.Fatalf("allocationRetryOnSameChannel(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
