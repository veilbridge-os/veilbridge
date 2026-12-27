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
		switch wire {
		case "disable_cookies", "random_trailers":
			switch strings.ToLower(value) {
			case "on", "true", "1", "yes":
				value = "true"
			case "off", "false", "0", "no":
				value = "false"
			default:
				return "", "", fmt.Errorf("invalid %s switch", wire)
			}
		case "header_protection_key":
			if _, err := b64ToHex(value); err != nil {
				return "", "", fmt.Errorf("invalid HeaderProtectionKey")
			}
		case "i1", "i2", "i3", "i4", "i5":
			if err := validatePacket(wire, value); err != nil {
				return "", "", err
			}
		case "jc", "jmin", "jmax", "s1", "s2", "s3", "s4":
			if n, err := strconv.ParseUint(value, 10, 16); err != nil || n > 9000 || (wire == "jc" && n > 128) {
				return "", "", fmt.Errorf("unsupported %s size", wire)
			}
		default:
			var r device.UintRange
			if r.FromString(value) != nil {
				return "", "", fmt.Errorf("invalid %s number or range", wire)
			}
		}
		return wire, value, nil
	}
	return "", "", nil
}

// The upstream parser skips text between tags. Refuse it explicitly.
func validatePacket(wire, value string) error {
	for tail := value; tail != ""; {
		tag, rest, ok := strings.Cut(tail, ">")
		if !ok || !strings.HasPrefix(tag, "<") || len(strings.Fields(tag)) > 2 {
			return fmt.Errorf("invalid %s packet", wire)
		}
		fields := strings.Fields(tag[1:])
		if len(fields) == 0 {
			return fmt.Errorf("empty %s packet tag", wire)
		}
		switch fields[0] {
		case "r", "rc", "rd":
			if len(fields) != 2 {
				return fmt.Errorf("invalid %s packet length", wire)
			}
			if n, err := strconv.ParseUint(fields[1], 10, 16); err != nil || n > 9000 {
				return fmt.Errorf("unsupported %s packet length", wire)
			}
		case "b", "t", "d", "ds", "dz":
		default:
			return fmt.Errorf("unsupported %s packet tag", wire)
		}
		tail = strings.TrimSpace(rest)
	}

	return nil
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

		switch section {
		case "interface":
			switch key {
			case "privatekey":
				sec.PrivateKey = val
			case "address":
				addresses := splitCSV(val)
				if len(addresses) == 0 {
					return core.Node{}, config.NodeSecret{}, fmt.Errorf("invalid Address")
				}
				sec.Address = addresses[0]
				if len(addresses) > 1 {
					warnings = append(warnings, "Address")
				}
			case "dns":
				sec.DNS = splitCSV(val)
			case "listenport":
				warnings = append(warnings, "ListenPort")
			case "table":
				warnings = append(warnings, "Table")
			case "mtu":
				mtu, err := strconv.Atoi(val)
				if err != nil || mtu < 576 || mtu > 9000 {
					return core.Node{}, config.NodeSecret{}, fmt.Errorf("invalid MTU")
				}
				sec.MTU = mtu
			default:
				if (key == "s3" || key == "s4") && val == "" {
					continue
				}
				wire, v, err := option(key, val)
				if wire == "" && err == nil {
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
			switch key {
			case "publickey":
				sec.PeerPublicKey = val
			case "presharedkey":
				sec.PresharedKey = val
			case "endpoint":
				endpoint = val
			case "allowedips":
				sec.AllowedIPs = splitCSV(val)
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
	if err != nil || host == "" || portErr != nil || number == 0 {
		return core.Node{}, config.NodeSecret{}, fmt.Errorf("amneziawg: invalid endpoint")
	}

	endpoint = net.JoinHostPort(host, strconv.FormatUint(number, 10))
	if err := validateOptions(sec.Obfuscation); err != nil {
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

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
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

func validateOptions(opts map[string]string) error {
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
	min, _ := strconv.Atoi(opts["jmin"])
	max, _ := strconv.Atoi(opts["jmax"])
	if min > max {
		return fmt.Errorf("Jmin exceeds Jmax")
	}
	if _, ok := opts["header_protection_key"]; ok {
		for _, k := range []string{"s1", "s2", "s3", "s4"} {
			size, _ := strconv.Atoi(opts[k])
			if size < device.HeaderCipherNonceSize {
				return fmt.Errorf("HeaderProtectionKey requires %s padding", k)
			}
		}
	}
	return nil
}
