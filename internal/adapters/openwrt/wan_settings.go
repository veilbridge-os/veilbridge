package openwrt

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

// defaultUplink is what OpenWrt calls the uplink out of the box. It is asked
// for when no connection leads outside: an unplugged cable, or PPPoE before
// its first login, is exactly when somebody opens the settings.
const defaultUplink = "wan"

// WANSettings reads what is written in the section of a connection, the draft
// included. An empty name means the uplink; a form that is being filled in
// names its own, so that the uplink changing under it does not swap the
// settings it is about.
//
// It is not derived from WANInfo. What the connection got (an address from the
// provider, its DNS servers) and what is set are different things, and a form
// filled from the first would write the provider's answers down as settings.
func (m networkManager) WANSettings(iface string) (core.WANSettings, error) {
	if m.run == nil {
		return core.WANSettings{}, core.ErrNotImplemented
	}
	if iface == "" {
		iface = defaultUplink
		switch wan, err := m.WANInfo(); {
		case err == nil:
			iface = wan.Interface.Name
		case !errors.Is(err, core.ErrNoWAN):
			return core.WANSettings{}, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), stageTimeout)
	defer cancel()
	s, found, err := m.wanSettingsOf(ctx, iface)
	if err == nil && !found {
		err = core.ErrNoWAN
	}
	return s, err
}

// wanSettingsOf reads the whole file at once: either every value is known or
// none is. A read that failed half way would show an empty gateway, and an
// empty gateway in the form means "remove it".
func (m networkManager) wanSettingsOf(ctx context.Context, iface string) (core.WANSettings, bool, error) {
	values, err := m.stagedValues(ctx, "network", nil)
	if err != nil {
		return core.WANSettings{}, false, err
	}
	section := "network." + iface
	// A modem's connection is made by netifd and has no section to change.
	if values[section] != "interface" {
		return core.WANSettings{}, false, nil
	}
	get := func(option string) string { return values[section+"."+option] }
	s := core.WANSettings{
		Interface: iface,
		Proto:     core.WANProto(get("proto")),
		Netmask:   get("netmask"),
		Gateway:   get("gateway"),
		DNS:       strings.Fields(get("dns")),

		HasPassword: get("password") != "",
	}
	if get("username") != "" {
		// `uci show` escapes a quote inside a value; `uci get` does not.
		if s.Username = m.uciGet(ctx, section+".username"); s.Username == "" {
			return core.WANSettings{}, false, fmt.Errorf("openwrt: read %s.username", section)
		}
	}
	// On a static address the servers are simply its servers: they say nothing
	// about refusing a provider's. Elsewhere, servers written beside the
	// provider's are the owner's too: hiding them would let the next save drop
	// them unseen.
	s.OwnDNS = s.Proto != core.WANProtoStatic && (get("peerdns") == "0" || len(s.DNS) > 0)
	// The address may be a list, and may carry the mask itself.
	if all := strings.Fields(get("ipaddr")); len(all) > 0 {
		s.Address = all[0]
		if ip, n, err := net.ParseCIDR(all[0]); err == nil {
			s.Address, s.Netmask = ip.String(), net.IP(n.Mask).String()
		}
	}
	return s, true, nil
}

// wanFields maps what a request calls a field to the keys it is stored in. An
// address and its mask may share one key ("192.0.2.1/24"), and the two DNS
// fields are only right together.
var wanFields = map[string][]string{
	"proto":    {"proto"},
	"address":  {"ipaddr", "netmask"},
	"netmask":  {"ipaddr", "netmask"},
	"gateway":  {"gateway"},
	"dns":      {"peerdns", "dns"},
	"ownDNS":   {"peerdns", "dns"},
	"username": {"username"},
	"password": {"password"},
}

// onlyChanged completes a request that names the fields it changes: the others
// are taken from the settings as they are now. It answers with the keys that
// may be written, nil for all of them.
//
// A change of the type may write any key: what the new type does not use, or
// uses otherwise, is decided by its rules and not by the form.
func onlyChanged(cfg core.WANConfig, now core.WANSettings) (core.WANConfig, map[string]bool, error) {
	if len(cfg.Only) == 0 {
		return cfg, nil, nil
	}
	changed := map[string]bool{}
	keys := map[string]bool{}
	for _, f := range cfg.Only {
		if _, known := wanFields[f]; !known {
			return cfg, nil, core.Refuse("only", fmt.Errorf("openwrt: %q is not a field of the uplink", f))
		}
		changed[f] = true
		for _, k := range wanFields[f] {
			keys[k] = true
		}
	}
	keep := func(field string, to *string, value string) {
		if !changed[field] {
			*to = value
		}
	}
	proto := string(cfg.Proto)
	keep("proto", &proto, string(now.Proto))
	cfg.Proto = core.WANProto(proto)
	keep("address", &cfg.Address, now.Address)
	keep("netmask", &cfg.Netmask, now.Netmask)
	keep("gateway", &cfg.Gateway, now.Gateway)
	keep("username", &cfg.Username, now.Username)
	keep("password", &cfg.Password, "")
	if !changed["ownDNS"] {
		cfg.OwnDNS = now.OwnDNS
	}
	if !changed["dns"] {
		cfg.DNS = now.DNS
	}
	if cfg.Proto != core.WANProtoStatic && !cfg.OwnDNS {
		cfg.DNS = nil
	}

	// A field the type does not use would be dropped without a word. That
	// happens when the type was changed elsewhere after the form was read.
	uses := map[core.WANProto][]string{
		core.WANProtoDHCP:   {"proto", "ownDNS"},
		core.WANProtoStatic: {"proto", "address", "netmask", "gateway", "dns"},
		core.WANProtoPPPoE:  {"proto", "ownDNS", "username", "password"},
	}[cfg.Proto]
	if cfg.OwnDNS {
		uses = append(uses, "dns")
	}
	if uses != nil {
		for _, f := range cfg.Only {
			if !slices.Contains(uses, f) {
				return cfg, nil, core.Refuse("only", fmt.Errorf(
					"openwrt: %s is not used by the connection type set now (%s): it was changed meanwhile", f, cfg.Proto))
			}
		}
	}
	if changed["proto"] {
		keys = nil
	}
	return cfg, keys, nil
}
