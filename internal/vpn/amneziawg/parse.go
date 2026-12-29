// Package amneziawg implements the AmneziaWG VPN engine (amneziawg-go, MIT) and
// the parser for its .conf files. Two Engine implementations live here: a
// netstackEngine (userspace, no kernel TUN) and a kernelEngine (a real awg0
// interface). The adapter picks which one — the TUN type is an adapter detail,
// decided by what the device can run. See DESIGN §5.
package amneziawg

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/amnezia-vpn/amneziawg-go/v3/device"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

// Wire names are also the only device keys allowed through from storage.
var deviceKeys = []string{
	"jc", "jmin", "jmax", "s1", "s2", "s3", "s4", "h1", "h2", "h3", "h4",
	"i1", "i2", "i3", "i4", "i5", "header_protection_key", "content_padding_addition",
	"rekey_after_time", "rekey_timeout", "reject_after_time", "keepalive_timeout",
	"max_handshake_attempts", "random_trailers", "disable_cookies",
}

func option(key, value string) (string, string, error) {
	for _, wire := range deviceKeys {
		if strings.ReplaceAll(wire, "_", "") != key && wire != key {
			continue
		}
		if wire == "disable_cookies" || wire == "random_trailers" {
			switch strings.ToLower(value) {
			case "on", "true", "1", "yes":
				value = "true"
			case "off", "false", "0", "no":
				value = "false"
			default:
				return wire, "", fmt.Errorf("invalid %s switch", wire)
			}
		}
		return wire, value, nil
	}
	return "", "", nil
}

// Parse accepts a single-peer client profile.
func Parse(name string, raw []byte) (core.Node, config.NodeSecret, error) {
	var (
		sec      config.NodeSecret
		section  string
		endpoint string
		lineNo   int
		havePeer bool
		warnings []string
	)
	sec.Obfuscation = map[string]string{}

	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	seen := map[string]bool{}
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#") {
			k, v, ok := strings.Cut(strings.TrimSpace(line[1:]), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "Name") && name == "" {
				name = strings.TrimSpace(v)
			}
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			if strings.HasPrefix(line, "[[") || strings.HasSuffix(line, "]]") {
				warnings = append(warnings, "Extra brackets")
			}
			section = strings.ToLower(strings.Trim(line, "[]"))
			if (section != "peer" && section != "interface") || seen[section] {
				return core.Node{}, config.NodeSecret{}, fmt.Errorf("unsupported or duplicate section on line %d", lineNo)
			}
			seen[section] = true
			if section == "peer" {
				havePeer = true
			}
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return core.Node{}, config.NodeSecret{}, fmt.Errorf("amneziawg: malformed line %d", lineNo)
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		if section == "" || seen[section+"."+key] || strings.ContainsAny(val, "\r\x00") {
			return core.Node{}, config.NodeSecret{}, fmt.Errorf("misplaced, invalid or repeated option on line %d", lineNo)
		}
		seen[section+"."+key] = true

		switch key {
		case "relaykey", "relaypath", "relay_key", "relay_path":
			return core.Node{}, config.NodeSecret{}, fmt.Errorf("unsupported %s", key)
		}
		switch key {
		case "advancedsecurity":
			if !strings.EqualFold(val, "off") && !strings.EqualFold(val, "on") {
				return core.Node{}, config.NodeSecret{}, fmt.Errorf("unsupported AdvancedSecurity")
			}
			warnings = append(warnings, "AdvancedSecurity")
			continue
		case "fwmark":
			if _, err := strconv.ParseUint(val, 0, 32); err != nil && val != "" && !strings.EqualFold(val, "off") {
				return core.Node{}, config.NodeSecret{}, fmt.Errorf("invalid FwMark")
			}
			warnings = append(warnings, "FwMark")
			continue
		case "address", "dns", "allowedips":
			if strings.HasSuffix(val, ",") {
				warnings = append(warnings, "Empty list item")
			}
		}
		switch section {
		case "interface":
			switch key {
			case "persistentkeepalive":
				warnings = append(warnings, "PersistentKeepalive")
			case "publickey", "endpoint":
				warnings = append(warnings, key)
			case "presharedkey", "allowedips":
				return core.Node{}, config.NodeSecret{}, fmt.Errorf("misplaced %s", key)
			case "privatekey":
				sec.PrivateKey = val
			case "address":
				for _, raw := range strings.Split(val, ",") {
					addr := strings.TrimSpace(raw)
					switch {
					case !validAddress(addr):
						warnings = append(warnings, "Address")
					case sec.Address == "":
						sec.Address = addr
					case sec.OtherAddress == "" && strings.Contains(addr, ":") != strings.Contains(sec.Address, ":"):
						sec.OtherAddress = addr
					default:
						warnings = append(warnings, "Address")
					}
				}
			case "dns":
				if val != "" {
					sec.DNS = splitCSV(val)
					if skippedDNS(sec.DNS) {
						warnings = append(warnings, "DNS entry")
					}
				}
			case "listenport":
				if _, err := strconv.ParseUint(val, 10, 16); err != nil && val != "" && !strings.EqualFold(val, "off") {
					return core.Node{}, config.NodeSecret{}, fmt.Errorf("invalid ListenPort")
				}
				warnings = append(warnings, "ListenPort")
			case "table":
				warnings = append(warnings, "Table")
			case "mtu":
				mtu, err := strconv.ParseUint(val, 10, 16)
				if err != nil || mtu < 576 || mtu > 9000 {
					return core.Node{}, config.NodeSecret{}, fmt.Errorf("invalid MTU")
				}
				sec.MTU = int(mtu)
			default:
				if (key == "s3" || key == "s4") && val == "" {
					continue
				}
				wire, v, err := option(key, val)
				if wire == "" {
					warnings = append(warnings, fmt.Sprintf("line %d", lineNo))
					continue
				}
				if err != nil {
					return core.Node{}, config.NodeSecret{}, fmt.Errorf("line %d: %w", lineNo, err)
				}
				if _, ok := sec.Obfuscation[wire]; ok {
					return core.Node{}, config.NodeSecret{}, fmt.Errorf("duplicate option on line %d", lineNo)
				}
				sec.Obfuscation[wire] = v
			}
		case "peer":
			if field, _, _ := option(key, val); field != "" {
				warnings = append(warnings, field)
				continue
			}
			switch key {
			case "dns", "mtu", "listenport", "table":
				warnings = append(warnings, key)
			case "privatekey", "address":
				return core.Node{}, config.NodeSecret{}, fmt.Errorf("misplaced %s", key)
			case "publickey":
				sec.PeerPublicKey = val
			case "presharedkey":
				if val == "" {
					warnings = append(warnings, "PresharedKey")
				}
				sec.PresharedKey = val
			case "endpoint":
				endpoint = val
			case "allowedips":
				sec.AllowedIPs = splitCSV(val)
				if len(sec.AllowedIPs) == 0 {
					warnings = append(warnings, "AllowedIPs")
				}
			case "persistentkeepalive":
				var r device.UintRange
				if r.FromString(val) != nil {
					return core.Node{}, config.NodeSecret{}, fmt.Errorf("invalid PersistentKeepalive interval")
				}
				if strings.Contains(val, "-") {
					sec.PersistentKeepaliveRange = val
				} else {
					interval, err := strconv.Atoi(val)
					if err != nil {
						return core.Node{}, config.NodeSecret{}, fmt.Errorf("invalid PersistentKeepalive interval")
					}
					sec.PersistentKeepalive = interval
				}
			default:
				warnings = append(warnings, fmt.Sprintf("line %d", lineNo))
			}
		}
	}

	if err := sc.Err(); err != nil {
		return core.Node{}, config.NodeSecret{}, fmt.Errorf("amneziawg: read config: %w", err)
	}

	if sec.PrivateKey == "" {
		return core.Node{}, config.NodeSecret{}, fmt.Errorf("amneziawg: missing [Interface] PrivateKey")
	}
	if !havePeer || sec.PeerPublicKey == "" {
		return core.Node{}, config.NodeSecret{}, fmt.Errorf("amneziawg: missing [Peer] PublicKey")
	}
	if endpoint == "" {
		return core.Node{}, config.NodeSecret{}, fmt.Errorf("amneziawg: missing [Peer] Endpoint")
	}
	host, port, err := net.SplitHostPort(endpoint)
	number, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || portErr != nil || number == 0 || strings.HasPrefix(endpoint, "[") && !strings.Contains(host, ":") {
		return core.Node{}, config.NodeSecret{}, fmt.Errorf("amneziawg: invalid endpoint")
	}

	endpoint = net.JoinHostPort(host, strconv.FormatUint(number, 10))
	if err := Validate(ToNodeConfig(endpoint, sec)); err != nil {
		return core.Node{}, config.NodeSecret{}, err
	}
	if name == "" {
		name = endpoint
	}
	node := core.Node{
		Warnings: warnings,
		ID:       ProfileID(endpoint, sec),
		Name:     name,
		Engine:   core.EngineAmneziaWG,
		Endpoint: endpoint,
	}
	return node, sec, nil
}

// ToNodeConfig builds the engine input from a stored secret and the node's
// endpoint. This is the bridge between persisted config and the live tunnel.
func ToNodeConfig(endpoint string, sec config.NodeSecret) vpn.NodeConfig {
	return vpn.NodeConfig{
		PrivateKey:               sec.PrivateKey,
		PeerPublicKey:            sec.PeerPublicKey,
		PresharedKey:             sec.PresharedKey,
		Endpoint:                 endpoint,
		Address:                  sec.Address,
		OtherAddress:             sec.OtherAddress,
		DNS:                      sec.DNS,
		AllowedIPs:               sec.AllowedIPs,
		PersistentKeepalive:      sec.PersistentKeepalive,
		PersistentKeepaliveRange: sec.PersistentKeepaliveRange,
		MTU:                      sec.MTU,
		Obfuscation:              sec.Obfuscation,
	}
}

// ProfileID ignores display names, comments and option ordering.
func ProfileID(endpoint string, sec config.NodeSecret) string {
	if sec.Obfuscation["s3"] == "" || sec.Obfuscation["s4"] == "" {
		sec.Obfuscation = maps.Clone(sec.Obfuscation)
		for _, k := range []string{"s3", "s4"} {
			if sec.Obfuscation[k] == "" {
				delete(sec.Obfuscation, k)
			}
		}
	}
	if len(sec.Obfuscation) == 0 {
		sec.Obfuscation = nil
	}
	if len(sec.DNS) == 0 {
		sec.DNS = nil
	}
	if len(sec.AllowedIPs) == 0 {
		sec.AllowedIPs = nil
	}
	raw, _ := json.Marshal(ToNodeConfig(endpoint, sec))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}

func skippedDNS(list []string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return !resolver(s) })
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// SameClient compares the normalized identities used by the engine.
func SameClient(a, b string) bool {
	if a == b {
		return true
	}
	x, err := b64ToHex(a)
	y, other := b64ToHex(b)
	var left, right device.NoisePrivateKey
	return err == nil && other == nil && left.FromHex(x) == nil && right.FromHex(y) == nil && left.Equals(right)
}

func validateOptions(opts map[string]string, sizes map[string]int) error {
	var headers [4]device.UintRange
	for i, k := range []string{"h1", "h2", "h3", "h4"} {
		value := opts[k]
		if value == "" {
			value = strconv.Itoa(i + 1)
		}
		if err := headers[i].FromString(value); err != nil {
			return fmt.Errorf("invalid %s", k)
		}
		for j := 0; j < i; j++ {
			if headers[i].Overlap(headers[j]) {
				return fmt.Errorf("H%d overlaps H%d", i+1, j+1)
			}
		}
	}
	if sizes["jmin"] > sizes["jmax"] {
		return fmt.Errorf("Jmin exceeds Jmax")
	}
	if _, ok := opts["header_protection_key"]; ok {
		for _, k := range []string{"s1", "s2", "s3", "s4"} {
			if sizes[k] < device.HeaderCipherNonceSize {
				return fmt.Errorf("HeaderProtectionKey requires %s padding", k)
			}
		}
	}
	return nil
}
