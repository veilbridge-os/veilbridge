package openwrt

import (
	"github.com/veilbridge-os/veilbridge/internal/config"
	"testing"
)

func TestMissingIPv6(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		n    []string
		want bool
	}{
		{"192.0.2.1/32", "", nil, true},
		{"192.0.2.1/32", "2001:db8::1/128", []string{"0.0.0.0/0"}, true},
		{"2001:db8::1/128", "", nil, false},
		{"2001:db8::1/128", "192.0.2.1/32", []string{"::/0"}, false},
	} {
		if missingIPv6(config.NodeSecret{Address: tc.a, OtherAddress: tc.b, AllowedIPs: tc.n}) != tc.want {
			t.Fatal(tc)
		}
	}
}
