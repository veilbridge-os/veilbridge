package openwrt

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

const (
	routeOnWAN    = `{"interface":[{"interface":"wan","up":true,"proto":"dhcp","l3_device":"eth1","ipv4-address":[{"address":"203.0.113.24","mask":24}],"route":[{"target":"0.0.0.0","mask":0,"nexthop":"203.0.113.1"}],"dns-server":["203.0.113.53"]}]}`
	routeOnLANWAN = `{"interface":[{"interface":"lanwan","up":true,"proto":"dhcp","l3_device":"eth1","route":[{"target":"0.0.0.0","mask":0,"nexthop":"203.0.113.1"}]}]}`
	noRoute       = `{"interface":[{"interface":"lan","up":true,"proto":"static","l3_device":"br-lan"}]}`
)

func settingsOf(dump string, values map[string]string) (core.WANSettings, *recordingRunner, error) {
	m := newNetworkManager(busJSON(dump))
	r := &recordingRunner{values: values}
	m.run = r.run
	s, err := m.WANSettings("")
	return s, r, err
}

// The form is filled from this: what is set, never what the provider answered.
func TestWANSettingsAreWhatIsWrittenDown(t *testing.T) {
	for name, c := range map[string]struct {
		dump   string
		values map[string]string
		want   core.WANSettings
	}{
		"DHCP: the provider's DNS servers are not a setting": {
			routeOnWAN, map[string]string{"network.wan": "interface", "network.wan.proto": "dhcp"},
			core.WANSettings{Interface: "wan", Proto: "dhcp"},
		},
		"DHCP with servers of one's own": {
			routeOnWAN, map[string]string{
				"network.wan": "interface", "network.wan.proto": "dhcp",
				"network.wan.peerdns": "0", "network.wan.dns": "198.51.100.9 198.51.100.10",
			},
			core.WANSettings{Interface: "wan", Proto: "dhcp", OwnDNS: true, DNS: []string{"198.51.100.9", "198.51.100.10"}},
		},
		"servers beside the provider's are shown too": {
			routeOnWAN, map[string]string{
				"network.wan": "interface", "network.wan.proto": "pppoe", "network.wan.username": "subscriber",
				"network.wan.password": "hunter2", "network.wan.dns": "198.51.100.9",
			},
			core.WANSettings{Interface: "wan", Proto: "pppoe", Username: "subscriber", HasPassword: true, OwnDNS: true, DNS: []string{"198.51.100.9"}},
		},
		"static": {
			routeOnWAN, map[string]string{
				"network.wan": "interface", "network.wan.proto": "static", "network.wan.ipaddr": "203.0.113.24",
				"network.wan.netmask": "255.255.255.0", "network.wan.gateway": "203.0.113.1",
			},
			core.WANSettings{Interface: "wan", Proto: "static", Address: "203.0.113.24", Netmask: "255.255.255.0", Gateway: "203.0.113.1"},
		},
		"static, the mask inside the address, two addresses": {
			routeOnWAN, map[string]string{
				"network.wan": "interface", "network.wan.proto": "static",
				"network.wan.ipaddr": "203.0.113.24/20 198.51.100.7/24",
			},
			core.WANSettings{Interface: "wan", Proto: "static", Address: "203.0.113.24", Netmask: "255.255.240.0"},
		},
		"the uplink is called otherwise": {
			routeOnLANWAN, map[string]string{
				"network.wan": "interface", "network.wan.proto": "pppoe",
				"network.lanwan": "interface", "network.lanwan.proto": "dhcp",
			},
			core.WANSettings{Interface: "lanwan", Proto: "dhcp"},
		},
		"static: its servers do not refuse a provider's": {
			routeOnWAN, map[string]string{
				"network.wan": "interface", "network.wan.proto": "static", "network.wan.dns": "203.0.113.53", "network.wan.peerdns": "0",
			},
			core.WANSettings{Interface: "wan", Proto: "static", DNS: []string{"203.0.113.53"}},
		},
		"the provider's servers off and none given": {
			routeOnWAN, map[string]string{"network.wan": "interface", "network.wan.proto": "dhcp", "network.wan.peerdns": "0"},
			core.WANSettings{Interface: "wan", Proto: "dhcp", OwnDNS: true},
		},
		"a cable is out: the settings are still there": {
			noRoute, map[string]string{
				"network.wan": "interface", "network.wan.proto": "static", "network.wan.ipaddr": "203.0.113.24",
				"network.wan.netmask": "255.255.255.0",
			},
			core.WANSettings{Interface: "wan", Proto: "static", Address: "203.0.113.24", Netmask: "255.255.255.0"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, _, err := settingsOf(c.dump, c.values)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.DNS) == 0 {
				got.DNS = nil
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestWANSettingsNeverCarryThePassword(t *testing.T) {
	got, _, err := settingsOf(routeOnWAN, map[string]string{
		"network.wan": "interface", "network.wan.proto": "pppoe", "network.wan.username": "u", "network.wan.password": "hunter2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := fmt.Sprintf("%+v", got); strings.Contains(out, "hunter2") || got.Username != "u" {
		t.Errorf("got %s", out)
	}
}

// A form being filled in is about one connection, whatever the uplink is now.
func TestWANSettingsOfANamedConnection(t *testing.T) {
	m := newNetworkManager(busJSON(routeOnLANWAN))
	m.run = (&recordingRunner{values: map[string]string{
		"network.wan": "interface", "network.wan.proto": "pppoe", "network.lanwan": "interface", "network.lanwan.proto": "dhcp",
	}}).run
	for ask, want := range map[string]string{"": "lanwan", "wan": "wan", "lanwan": "lanwan"} {
		if got, err := m.WANSettings(ask); err != nil || got.Interface != want {
			t.Errorf("asked %q: %+v, %v", ask, got, err)
		}
	}
	if _, err := m.WANSettings("wwan_4"); !errors.Is(err, core.ErrNoWAN) {
		t.Errorf("a connection without a section: err = %v", err)
	}
}

// A read that failed is not an empty setting: saved back, it would remove one.
func TestWANSettingsFailWhole(t *testing.T) {
	stored := map[string]string{"network.wan": "interface", "network.wan.proto": "pppoe", "network.wan.username": "u"}
	for _, broken := range []string{"show", "username"} {
		r := &recordingRunner{values: stored}
		m := newNetworkManager(busJSON(routeOnWAN))
		m.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " "), broken) {
				return nil, errors.New("signal: killed")
			}
			return r.run(ctx, name, args...)
		}
		if got, err := m.WANSettings(""); err == nil || errors.Is(err, core.ErrNoWAN) {
			t.Errorf("%s killed: %+v, %v; want a failure", broken, got, err)
		}
	}
}

func TestWANSettingsWithoutSuchAConnection(t *testing.T) {
	for name, values := range map[string]map[string]string{
		"nothing called wan": {"network.lan": "interface"},
		"wan is not one":     {"network.wan": "device"},
	} {
		if _, _, err := settingsOf(noRoute, values); !errors.Is(err, core.ErrNoWAN) {
			t.Errorf("%s: err = %v, want ErrNoWAN", name, err)
		}
	}
	if _, err := (networkManager{}).WANSettings(""); !errors.Is(err, core.ErrNotImplemented) {
		t.Errorf("without a runner: err = %v, want ErrNotImplemented", err)
	}
}

// A field left empty in the form is an answer, on the types that show it.
func TestStagingAnEmptyFieldRemovesTheSetting(t *testing.T) {
	static := map[string]string{
		"network.wan": "interface", "network.wan.proto": "static", "network.wan.ipaddr": "203.0.113.24", "network.wan.netmask": "255.255.255.0",
		"network.wan.gateway": "203.0.113.1", "network.wan.dns": "203.0.113.1",
	}
	pppoe := map[string]string{
		"network.wan": "interface", "network.wan.proto": "pppoe", "network.wan.username": "u", "network.wan.peerdns": "0", "network.wan.dns": "198.51.100.9",
	}
	for name, c := range map[string]struct {
		values map[string]string
		cfg    core.WANConfig
		want   []string
	}{
		"static": {
			static, core.WANConfig{Interface: "wan", Proto: "static", Address: "203.0.113.24", Netmask: "255.255.255.0"},
			[]string{"network.wan.gateway", "network.wan.dns"},
		},
		"PPPoE back to the provider's servers": {
			pppoe, core.WANConfig{Interface: "wan", Proto: "pppoe", Username: "u"},
			[]string{"network.wan.peerdns", "network.wan.dns"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, r := writerWith(c.values)
			changes, err := m.StageWAN(c.cfg)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, call := range r.calls {
				if len(call) == 3 && call[1] == "delete" {
					got = append(got, call[2])
				}
			}
			if !reflect.DeepEqual(got, c.want) || len(changes) != len(c.want) || len(r.sets()) != 0 {
				t.Errorf("removed %v, set %v, %d rows; want only %v removed", got, r.sets(), len(changes), c.want)
			}
		})
	}
}

func TestStagingOwnServersOnPPPoETurnsTheProvidersOff(t *testing.T) {
	m, r := writerWith(map[string]string{"network.wan.proto": "pppoe", "network.wan.username": "u"})
	if _, err := m.StageWAN(core.WANConfig{Interface: "wan", Proto: "pppoe", Username: "u", DNS: []string{"198.51.100.9"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := r.sets(), []string{"network.wan.peerdns=0", "network.wan.dns=198.51.100.9"}; !reflect.DeepEqual(got, want) {
		t.Errorf("staged %v, want %v", got, want)
	}
}

// An address stored with its mask, saved unchanged, is not an edit.
func TestStagingTheSameAddressSpeltOtherwiseIsNoEdit(t *testing.T) {
	stored := map[string]string{"network.wan": "interface", "network.wan.proto": "static", "network.wan.ipaddr": "203.0.113.24/24"}
	m, r := writerWith(stored)
	cfg := core.WANConfig{Interface: "wan", Proto: "static", Address: "203.0.113.24", Netmask: "255.255.255.0"}
	if changes, err := m.StageWAN(cfg); err != nil || len(changes) != 0 || len(r.sets()) != 0 {
		t.Errorf("unchanged: %v, %v, staged %v", changes, err, r.sets())
	}
	m, r = writerWith(stored)
	cfg.Netmask = "255.255.0.0"
	if _, err := m.StageWAN(cfg); err != nil {
		t.Fatal(err)
	}
	if got, want := r.sets(), []string{"network.wan.ipaddr=203.0.113.24", "network.wan.netmask=255.255.0.0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("another mask: staged %v, want %v", got, want)
	}
}

// No servers at all is kept where it is so, and never set by a forgotten field.
func TestStagingOwnServersWithNoneGiven(t *testing.T) {
	cfg := core.WANConfig{Interface: "wan", Proto: "pppoe", Username: "new", OwnDNS: true}
	m, r := writerWith(map[string]string{
		"network.wan": "interface", "network.wan.proto": "pppoe", "network.wan.username": "old", "network.wan.peerdns": "0",
	})
	if _, err := m.StageWAN(cfg); err != nil {
		t.Fatal(err)
	}
	if got, want := r.sets(), []string{"network.wan.username=new"}; !reflect.DeepEqual(got, want) {
		t.Errorf("already so: staged %v, want %v", got, want)
	}
	for _, c := range r.calls {
		if len(c) > 1 && c[1] == "delete" {
			t.Errorf("already so: removed %v", c)
		}
	}
	for name, stored := range map[string]map[string]string{
		"provider's":      {"network.wan": "interface", "network.wan.proto": "pppoe"},
		"own ones erased": {"network.wan": "interface", "network.wan.proto": "pppoe", "network.wan.peerdns": "0", "network.wan.dns": "198.51.100.9"},
	} {
		m, r := writerWith(stored)
		_, err := m.StageWAN(cfg)
		var fe *core.FieldError
		if !errors.As(err, &fe) || fe.Field != "dns" || len(r.sets()) != 0 {
			t.Errorf("%s: err = %v, staged %v; want a refusal about dns", name, err, r.sets())
		}
	}
}

// Only the fields the owner changed are written; the rest is what the router
// has by now, not what the form was opened with.
func TestStagingOnlyTheChangedFields(t *testing.T) {
	static := map[string]string{
		"network.wan": "interface", "network.wan.proto": "static", "network.wan.ipaddr": "203.0.113.24/24",
		"network.wan.gateway": "203.0.113.2", "network.wan.dns": "203.0.113.53",
	}
	pppoe := map[string]string{
		"network.wan": "interface", "network.wan.proto": "pppoe", "network.wan.username": "old",
		"network.wan.password": "hunter2", "network.wan.dns": "198.51.100.9",
	}
	for name, c := range map[string]struct {
		stored  map[string]string
		cfg     core.WANConfig
		sets    string
		deleted string
	}{
		"DNS, with an old gateway beside it": {
			static, core.WANConfig{Only: []string{"dns"}, Proto: "static", Gateway: "203.0.113.1", DNS: []string{"198.51.100.9"}},
			"network.wan.dns=198.51.100.9", "",
		},
		"nothing but the field is needed": {
			static, core.WANConfig{Only: []string{"gateway"}, Gateway: "203.0.113.3"}, "network.wan.gateway=203.0.113.3", "",
		},
		"an emptied gateway is removed, the DNS stays": {
			static, core.WANConfig{Only: []string{"gateway"}}, "", "network.wan.gateway",
		},
		"an address stored with its mask": {
			static, core.WANConfig{Only: []string{"address"}, Address: "203.0.113.30"},
			"network.wan.ipaddr=203.0.113.30 network.wan.netmask=255.255.255.0", "",
		},
		"a login: the password and the servers beside the provider's are left alone": {
			pppoe, core.WANConfig{Only: []string{"username"}, Username: "new"}, "network.wan.username=new", "",
		},
		"the type: a static uplink's servers do not come along": {
			static, core.WANConfig{Only: []string{"proto"}, Proto: "dhcp"}, "network.wan.proto=dhcp", "network.wan.dns",
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, r := writerWith(c.stored)
			c.cfg.Interface = "wan"
			if _, err := m.StageWAN(c.cfg); err != nil {
				t.Fatal(err)
			}
			var deleted []string
			for _, call := range r.calls {
				if len(call) == 3 && call[1] == "delete" {
					deleted = append(deleted, call[2])
				}
			}
			if got := strings.Join(r.sets(), " "); got != c.sets || strings.Join(deleted, " ") != c.deleted {
				t.Errorf("set %q, removed %q; want %q and %q", got, deleted, c.sets, c.deleted)
			}
		})
	}
}

func TestStagingAChangedFieldTheTypeDoesNotUseIsRefused(t *testing.T) {
	for name, cfg := range map[string]core.WANConfig{
		"the type was changed elsewhere": {Only: []string{"address"}, Address: "203.0.113.30"},
		"no such field":                  {Only: []string{"mtu"}},
	} {
		m, r := writerWith(map[string]string{"network.wan": "interface", "network.wan.proto": "dhcp"})
		cfg.Interface = "wan"
		_, err := m.StageWAN(cfg)
		var fe *core.FieldError
		if !errors.As(err, &fe) || fe.Field != "only" || len(r.sets()) != 0 {
			t.Errorf("%s: err = %v, staged %v; want a refusal", name, err, r.sets())
		}
	}
}

func TestWANSettingsSayWhetherAPasswordIsSet(t *testing.T) {
	for password, want := range map[string]bool{"": false, "hunter2": true} {
		stored := map[string]string{"network.wan": "interface", "network.wan.proto": "pppoe"}
		if password != "" {
			stored["network.wan.password"] = password
		}
		if got, _, err := settingsOf(routeOnWAN, stored); err != nil || got.HasPassword != want {
			t.Errorf("password %q: %+v, %v", password, got, err)
		}
	}
}
