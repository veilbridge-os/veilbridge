package amneziawg

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
)

func TestLocalRefresh(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LAB", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	mock := `#!/bin/sh
cd "$LAB"
case "$1" in
 -t) cat live ;;
 -f) echo x >>writes; cat >live ;;
 *) exit 2 ;;
esac
`
	if err := os.WriteFile(dir+"/nft", []byte(mock), 0700); err != nil {
		t.Fatal(err)
	}
	dev, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skip("no loopback")
	}
	idx := dev.Index
	if err := ProtectLocal(context.Background(), "other", idx); err == nil {
		t.Fatal("unowned name")
	}
	rules := localRules("awg0", idx)
	localMu.Lock()
	liveLocal["lo"] = idx
	localMu.Unlock()
	defer func() { localMu.Lock(); delete(liveLocal, "lo"); localMu.Unlock() }()
	check := func(want int) {
		t.Helper()
		if !refreshLocal("lo", idx, "vb_local_awg0", rules) {
			t.Fatal("unexpected stop")
		}
		got, _ := os.ReadFile(dir + "/writes")
		if strings.Count(string(got), "x") != want {
			t.Fatal("writes", string(got))
		}
	}
	check(1)
	check(1)
	if err := os.WriteFile(dir+"/live", []byte(fmt.Sprintf(`comment "vb-local-%d"`, idx+1)), 0600); err != nil {
		t.Fatal(err)
	}
	check(2)
	if refreshLocal("lo", idx+1, "vb_local_awg0", rules) {
		t.Fatal("wrong index")
	}
	localMu.Lock()
	delete(liveLocal, "lo")
	localMu.Unlock()
	if refreshLocal("lo", idx, "vb_local_awg0", rules) {
		t.Fatal("recreated stopped table")
	}
}
