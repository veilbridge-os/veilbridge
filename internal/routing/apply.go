package routing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

var policyMarker = regexp.MustCompile(`comment "vb-[0-9a-f]{24}"`)

// Apply renders rules and feeds the script to `nft -f -`. It is idempotent: the
// script (via Render) deletes and recreates VeilBridge's table wholesale.
// Requires nft on PATH and CAP_NET_ADMIN (root).
func (g Generator) Apply(ctx context.Context, rules []core.RouteRule) error {
	script, err := g.Render(rules)
	if err != nil {
		return err
	}
	// Read back this generation, not just a chain left by a previous load.
	tag, live, err := Policy(ctx, TableName, script)
	if err != nil {
		return err
	}
	if g.Emergency && live != "" && (!g.ReplaceUnmarked || policyMarker.MatchString(live)) {
		return verify(script, []byte(live))
	}
	if g.Background && live != "" && verify(script, []byte(live)) == nil {
		return nil
	}
	tagged := strings.ReplaceAll(script, "    ct direction reply return\n", "    ct direction reply return comment \""+tag+"\"\n")
	if live == "" {
		tagged = strings.Replace(tagged, "add table inet "+TableName, "create table inet "+TableName, 1)
	}
	if !g.Emergency && !g.Background {
		_, pair, err := Policy(ctx, "vb_pair", "")
		if err != nil {
			return err
		}
		if strings.Contains(pair, "chain veilbridge_owner {") && policyMarker.MatchString(pair) {
			tagged = "delete table inet vb_pair\n" + tagged
		}
	}
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = bytes.NewBufferString(tagged)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("routing: nft apply failed: %w: %s", err, stderr.String())
	}
	out, err := exec.CommandContext(ctx, "nft", "-t", "list", "table", "inet", TableName).Output()
	if err != nil {
		return fmt.Errorf("routing: read policy: %w", err)
	}
	return verify(script, out)
}

// Policy checks generation, not individual rules. Only inet veilbridge and inet vb_pair are ours.
func Policy(ctx context.Context, name, script string) (string, string, error) {
	if name != TableName && name != "vb_pair" {
		return "", "", fmt.Errorf("unknown policy table %s", name)
	}
	tag := generation(script)
	out, err := exec.CommandContext(ctx, "nft", "-t", "list", "table", "inet", name).Output()
	if err != nil {
		tables, e := exec.CommandContext(ctx, "nft", "list", "tables").Output()
		if e != nil || strings.Contains("\n"+string(tables), "\ntable inet "+name+"\n") {
			return "", "", fmt.Errorf("read policy: %w", err)
		}
		return tag, "", nil
	}
	return tag, string(out), nil
}

func generation(script string) string {
	digest := sha256.Sum256([]byte(script))
	return fmt.Sprintf("vb-%x", digest[:12])
}

// Verify compares the durable generation with the comments on both hooks.
func (g Generator) Verify(rules []core.RouteRule, out []byte) error {
	script, e := g.Render(rules)
	if e != nil {
		return e
	}
	return verify(script, out)
}

func verify(script string, out []byte) error {
	tag := generation(script)
	want := 1
	if strings.Contains(script, "\n  chain protect {") {
		want = 2
	}
	if bytes.Count(out, []byte(tag)) != want || !bytes.Contains(out, []byte("hook prerouting")) || (want == 1 && bytes.Contains(out, []byte("hook forward"))) ||
		(want == 2 && (!bytes.Contains(out, []byte("hook forward")) || !bytes.Contains(out, []byte("drop")))) {
		return fmt.Errorf("routing: could not verify the installed policy")
	}
	return nil
}
