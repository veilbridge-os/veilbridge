package packaging

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemovalTables(t *testing.T) {
	script, err := os.ReadFile("scripts/prerm.sh")
	if err != nil {
		t.Fatal(err)
	}
	// Keep the host's init script and daemon out of this test.
	body := strings.NewReplacer("/etc/init.d/veilbridge", "./no-init", "/usr/bin/veilbridged", "./no-daemon").Replace(string(script))
	for _, action := range []string{"remove", "upgrade"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			for name, code := range map[string]string{
				"ip": "exit 1",
				"nft": `echo "$*" >> calls
exit 1`, // Missing tables must not abort removal.
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+code+"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("/bin/sh", "-c", body, "prerm", action)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + dir}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got, err := os.ReadFile(filepath.Join(dir, "calls"))
			if action == "upgrade" && os.IsNotExist(err) {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if action == "upgrade" || string(got) != "delete table inet veilbridge\ndelete table inet veilbridge_traffic\n" {
				t.Fatalf("unexpected nft calls: %q", got)
			}
		})
	}
}
