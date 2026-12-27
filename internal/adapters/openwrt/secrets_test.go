package openwrt

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

const typedSecret = "Typed Secret=9'"

// The write that fails is the one of the password itself: its text is shown
// under the form.
func TestAFailedPasswordWriteDoesNotNameThePassword(t *testing.T) {
	r := &recordingRunner{values: map[string]string{"network.wan": "interface", "network.wan.proto": "pppoe"}}
	m := networkManager{run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[0] == "set" && strings.HasPrefix(args[1], "network.wan.password=") {
			// The words of runCommand.
			return nil, fmt.Errorf("%s %s: %w: ", name, strings.Join(args, " "), context.DeadlineExceeded)
		}
		return r.run(ctx, name, args...)
	}}
	_, err := m.StageWAN(core.WANConfig{Interface: "wan", Proto: "pppoe", Username: "u", Password: typedSecret})
	if err == nil {
		t.Fatal("the failure was swallowed")
	}
	if strings.Contains(err.Error(), typedSecret) || !strings.Contains(err.Error(), "network.wan.password") {
		t.Errorf("err = %v; want the setting named and not its value", err)
	}
	if !strings.Contains(err.Error(), "deadline exceeded") {
		t.Errorf("err = %v; the reason went with the password", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the reason is no longer recognised: %v", err)
	}
}

// The same with the real runner. There is no uci where the tests run, or it
// has no such configuration: the command fails either way.
func TestRunCommandKeepsSecretsOutOfItsErrors(t *testing.T) {
	for _, key := range []string{"no_such_config.wan.password", "no_such_config.radio.key"} {
		_, err := runCommand(context.Background(), "uci", "-c", t.TempDir(), "set", key+"="+typedSecret)
		if err == nil {
			t.Fatal("the command was expected to fail")
		}
		if strings.Contains(err.Error(), typedSecret) || !strings.Contains(err.Error(), key) {
			t.Errorf("err = %v; want the key and not the value", err)
		}
	}
}

func TestWithoutSecrets(t *testing.T) {
	listing := errors.New("uci -q show network: signal: killed: network.wan.username='u'\nnetwork.wan.password='" + typedSecret + "'\nnetwork.wan.mtu='1492'")
	got := withoutSecrets(listing, []string{"-q", "show", "network"}).Error()
	if strings.Contains(got, "Typed") || !strings.Contains(got, "username='u'") || !strings.Contains(got, "mtu='1492'") {
		t.Errorf("a listing cut short: %q", got)
	}
	echoed := errors.New("uci set network.wan.password=" + typedSecret + ": exit status 1: uci: cannot parse " + typedSecret)
	if got := withoutSecrets(echoed, []string{"set", "network.wan.password=" + typedSecret}).Error(); strings.Contains(got, "Typed") || !strings.Contains(got, "exit status 1: uci: cannot parse") {
		t.Errorf("echoed by the program: %q", got)
	}
	plain := errors.New("uci set network.wan.gateway=203.0.113.1: exit status 1")
	if withoutSecrets(plain, []string{"set", "network.wan.gateway=203.0.113.1"}) != plain {
		t.Error("an error without a secret was changed")
	}
}
