package amneziawg

import (
	"fmt"
	"strings"
	"testing"
)

func TestLocalProtection(t *testing.T) {
	for i, name := range []string{"awg0", "vbawg1"} {
		idx := 43 + i
		rules := localRules(name, idx)
		for _, part := range []string{
			"create table inet vb_local_" + name,
			"table inet vb_local_" + name + " {",
			"chain veilbridge_local_owner",
			"hook input priority -5",
			fmt.Sprintf("iif != %d return", idx),
			"meta l4proto udp ct state established update @replies { ct id }",
			"meta l4proto udp ct state established counter drop",
			"ct state established,related return",
			"meta l4proto { icmp, ipv6-icmp } return",
			"counter drop",
			"hook output priority -5",
			fmt.Sprintf("oif %d return", idx),
			"icmp type destination-unreachable icmp code port-unreachable ct id @replies counter drop",
			"icmpv6 type destination-unreachable icmpv6 code 4 ct id @replies counter drop",
		} {
			_, tail, ok := strings.Cut(rules, part)
			if !ok {
				t.Fatalf("missing or misplaced %q", part)
			}
			rules = tail
		}
		for _, s := range []string{"delete table", "iifname", "oifname", "mark set", "hook forward", "fw4", " reject"} {
			if strings.Contains(localRules(name, idx), s) {
				t.Fatalf("unexpected %q", s)
			}
		}
	}
	if localRules("other", 1) != "" || localRules("awg0", 0) != "" {
		t.Fatal("unowned interface")
	}
}
