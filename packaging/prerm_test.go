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
	body := strings.NewReplacer("/etc/init.d/veilbridge", "./no-init", "/usr/bin/veilbridged", "./daemon").Replace(string(script))
	if strings.Contains(body, "route flush") || strings.Contains(body, "rule del priority") {
		t.Fatal("unscoped deletion")
	}
	for action, want := range map[string]string{"remove": "-cleanup-awg -force", "upgrade": "-cleanup-awg"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "daemon"), []byte("#!/bin/sh\necho \"$*\"\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sh", "-c", body, "prerm", action)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + dir}
		out, err := cmd.CombinedOutput()
		if err == nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("%s: %q, %v", action, out, err)
		}
	}
}
