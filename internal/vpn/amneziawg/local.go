package amneziawg

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Each live engine (including a candidate) owns one table. Use the kernel
// index, not a name which another interface may inherit after a crash.
func localRules(name string, index int) string {
	if (name != "awg0" && name != "vbawg1") || index <= 0 {
		return ""
	}
	// Only local input can populate replies. A UDP reply to a closed socket
	// passes fw4 as established. Its immediate ICMP error shares the connection
	// ID. If the bounded set cannot record it, fail closed for that local
	// datagram. Forwarded packets never enter this chain.
	return fmt.Sprintf(`create table inet vb_local_%[1]s
table inet vb_local_%[1]s {
 chain veilbridge_local_owner { }
 set replies { typeof ct id; flags dynamic,timeout; timeout 2s; size 8192; }
 chain input { type filter hook input priority -5; policy accept;
  iif != %[2]d return
  meta l4proto udp ct state established update @replies { ct id } counter return
  meta l4proto udp ct state established counter drop
  ct state established,related return
  meta l4proto { icmp, ipv6-icmp } return
  counter drop
 }
 chain output { type filter hook output priority -5; policy accept;
  oif %[2]d return
  icmp type destination-unreachable icmp code port-unreachable ct id @replies counter drop
  icmpv6 type destination-unreachable icmpv6 code 4 ct id @replies counter drop
 }
}
`, name, index)
}

func applyLocal(ctx context.Context, rules string) error {
	if rules == "" {
		return errors.New("invalid tunnel interface")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(rules)
	if cmd.Run() != nil {
		return errors.New("cannot update local tunnel protection")
	}
	return nil
}

// ProtectLocal runs before the interface is brought up.
func ProtectLocal(ctx context.Context, name string, index int) error {
	return applyLocal(ctx, localRules(name, index))
}

// ClearLocal runs after link removal, including recovery on daemon start.
func ClearLocal(name string) error {
	if name != "awg0" && name != "vbawg1" {
		return errors.New("invalid tunnel interface")
	}
	// Require our marker in the same transaction. An unrelated table
	// with a colliding name must survive both startup and shutdown.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := applyLocal(ctx, fmt.Sprintf("delete chain inet vb_local_%[1]s veilbridge_local_owner\ndelete table inet vb_local_%[1]s\n", name))
	if err != nil {
		tables, listErr := exec.CommandContext(ctx, "nft", "list", "tables").Output()
		if listErr == nil && !strings.Contains("\n"+string(tables), "\ntable inet vb_local_"+name+"\n") {
			return nil
		}
	}
	return err
}
