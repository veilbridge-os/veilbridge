package amneziawg

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/amnezia-vpn/amneziawg-go/v3/conn"
	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

// Conservative setconf envelope exercised with awg 3.1.20260812 and
// amneziawg 3.1.20261113-02. None of these limits applies to Go.
const (
	maxRecord    = 2890
	maxSpecText  = 2400
	maxSpecBytes = 1200
	maxSpecTotal = 1500
	maxSpecTags  = 6
)

var modulePadding = [...]int{41, 86, 29, 17}

// Validate also runs on stored profiles before any engine or candidate is created.
func Validate(c vpn.NodeConfig) error {
	_, err := checkProfile(c)
	return err
}

// PrepareAWG returns either a canonical setconf record, a Go-only reason,
// or a validation error. The caller owns the secret buffer and must clear it.
func PrepareAWG(c vpn.NodeConfig) (record []byte, goOnly string, err error) {
	p, err := checkProfile(c)
	if err != nil {
		return nil, "", err
	}
	if p.reason != "" {
		return nil, p.reason, nil
	}
	var b bytes.Buffer
	b.Grow(maxRecord)
	fmt.Fprintf(&b, "[Interface]\nPrivateKey = %s\nFwMark = %d\n", p.private, vpn.BypassMark)
	for _, line := range p.lines {
		fmt.Fprintln(&b, line)
	}
	fmt.Fprintf(&b, "\n[Peer]\nPublicKey = %s\n", p.public)
	if p.psk != "" {
		fmt.Fprintf(&b, "PresharedKey = %s\n", p.psk)
	}
	fmt.Fprintf(&b, "Endpoint = %s\nAllowedIPs = %s\n", p.endpoint, strings.Join(p.allowed, ", "))
	if !p.keep.IsZero() {
		fmt.Fprintf(&b, "PersistentKeepalive = %s\n", p.keep.ToString())
	}
	// awg 3.1.20260812 uses a 4 KiB netlink buffer. Bound the text too,
	// independently of tag expansion and the number of binary prefix attributes.
	if b.Len() > maxRecord {
		clear(b.Bytes())
		return nil, "awg configuration size", nil
	}
	return b.Bytes(), "", nil
}

type profile struct {
	private, public, psk string
	endpoint             netip.AddrPort
	allowed              []string
	keep                 device.UintRange
	lines                []string
	reason               string
}

func (p *profile) useGo(field string) {
	if p.reason == "" {
		p.reason = field + " outside tested module settings"
	}
}

func (p *profile) key(field, s string) ([]byte, error) {
	if len(s) != 44 {
		return nil, fmt.Errorf("invalid key")
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw) != 32 {
		return nil, fmt.Errorf("invalid key")
	}
	if bytes.Equal(raw, make([]byte, 32)) {
		if field != "PresharedKey" {
			return nil, fmt.Errorf("invalid key")
		}
		p.useGo(field)
	}
	if base64.StdEncoding.EncodeToString(raw) != s {
		p.useGo(field)
	}
	return raw, nil
}

func usable(a netip.Addr) bool {
	return a.IsValid() && a.Zone() == "" && !a.IsUnspecified() && !a.IsMulticast() && !a.Is4In6() && a != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

func validHost(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

func resolver(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && usable(a) && a.IsGlobalUnicast()
}

func validAddress(s string) bool {
	if a, err := netip.ParseAddr(s); err == nil {
		return usable(a)
	}
	prefix, err := netip.ParsePrefix(s)
	return err == nil && usable(prefix.Addr())
}

func checkProfile(c vpn.NodeConfig) (profile, error) {
	var p profile
	if c.IgnoredOptions {
		p.useGo("Ignored profile options")
	}
	raw, err := p.key("PrivateKey", c.PrivateKey)
	if err != nil {
		return profile{}, fmt.Errorf("invalid PrivateKey")
	}
	private, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return profile{}, fmt.Errorf("invalid PrivateKey")
	}
	p.private = base64.StdEncoding.EncodeToString(raw)
	pub, err := p.key("PeerPublicKey", c.PeerPublicKey)
	if err != nil {
		return profile{}, fmt.Errorf("invalid PublicKey")
	}
	peer, err := ecdh.X25519().NewPublicKey(pub)
	if err != nil || private.PublicKey().Equal(peer) {
		return profile{}, fmt.Errorf("invalid PublicKey")
	}
	shared, err := private.ECDH(peer)
	clear(shared)
	if err != nil {
		return profile{}, fmt.Errorf("invalid PublicKey")
	}
	p.public = base64.StdEncoding.EncodeToString(pub)
	if c.PresharedKey != "" {
		k, err := p.key("PresharedKey", c.PresharedKey)
		if err != nil {
			return profile{}, fmt.Errorf("invalid PresharedKey")
		}
		p.psk = base64.StdEncoding.EncodeToString(k)
	}
	host, port, err := net.SplitHostPort(c.Endpoint)
	n, pe := strconv.ParseUint(port, 10, 16)
	if err != nil || pe != nil || n == 0 {
		return profile{}, fmt.Errorf("invalid Endpoint port")
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if !usable(a) {
			return profile{}, fmt.Errorf("invalid Endpoint")
		}
		p.endpoint = netip.AddrPortFrom(a, uint16(n))
		if !a.Is4() {
			p.useGo("Endpoint")
		}
	} else if validHost(host) && !strings.HasPrefix(c.Endpoint, "[") {
		p.useGo("Endpoint hostname")
	} else {
		return profile{}, fmt.Errorf("invalid Endpoint")
	}
	if !validAddress(c.Address) || c.OtherAddress != "" && (!validAddress(c.OtherAddress) ||
		strings.Contains(c.Address, ":") == strings.Contains(c.OtherAddress, ":")) {
		return profile{}, fmt.Errorf("invalid Address")
	}
	for _, s := range c.DNS {
		if strings.ContainsAny(s, "\r\n\x00=") {
			return profile{}, fmt.Errorf("invalid DNS")
		}
		if !resolver(s) {
			p.useGo("DNS")
		}
	}
	for _, s := range c.AllowedIPs {
		prefix, err := netip.ParsePrefix(s)
		if err != nil || prefix.Addr().Is4In6() {
			return profile{}, fmt.Errorf("invalid AllowedIPs")
		}
		p.allowed = append(p.allowed, prefix.Masked().String())
	}
	if len(p.allowed) == 0 {
		p.allowed = []string{"0.0.0.0/0", "::/0"}
	}
	if len(p.allowed) > 2 {
		p.useGo("AllowedIPs")
	}
	if c.PersistentKeepaliveRange != "" {
		if c.PersistentKeepalive != 0 || p.keep.FromString(c.PersistentKeepaliveRange) != nil || p.keep.Lo() == 0 && p.keep.Hi() == 1<<32-1 {
			return profile{}, fmt.Errorf("invalid PersistentKeepalive")
		}
		p.useGo("PersistentKeepalive range")
	} else {
		if c.PersistentKeepalive < 0 || uint64(c.PersistentKeepalive) > 1<<32-1 {
			return profile{}, fmt.Errorf("invalid PersistentKeepalive")
		}
		n := uint32(c.PersistentKeepalive)
		p.keep.FromUint32(n, n)
		if n > 65535 {
			p.useGo("PersistentKeepalive")
		}
	}
	mtu := tunnelMTU(c)
	if mtu < 576 || mtu > 9000 {
		return profile{}, fmt.Errorf("invalid MTU")
	}
	if err := p.options(c.Obfuscation, mtu); err != nil {
		return profile{}, err
	}
	return p, nil
}

func (p *profile) options(opts map[string]string, mtu int) error {
	for k := range opts {
		if !slices.Contains(deviceKeys, k) {
			return fmt.Errorf("unsupported Obfuscation field")
		}
	}
	total, encoded, chains := 0, 0, 0
	sizes := map[string]int{}
	var padding uint32
	for _, k := range deviceKeys {
		v, ok := opts[k]
		if !ok || v == "" && (k == "s3" || k == "s4" || k[0] == 'i') {
			continue
		}
		if v == "" || strings.ContainsAny(v, "\r\n\x00") || len(k)+len(v)+2 > 65535 {
			return fmt.Errorf("invalid %s", k)
		}
		switch k {
		case "i1", "i2", "i3", "i4", "i5":
			spec, size, compatible, err := packet(v)
			if err != nil {
				return fmt.Errorf("invalid %s packet", k)
			}
			chains++
			total += size
			encoded += len(spec)
			// Below the tested 1700-byte readback ceiling; repeated short tags
			// may exceed the text budget even with a small expanded payload.
			if !compatible || size > maxSpecBytes || total > maxSpecTotal || encoded > maxSpecText {
				p.useGo(k)
			}
			p.lines = append(p.lines, "I"+k[1:]+" = "+spec)
		case "jc", "jmin", "jmax", "s1", "s2", "s3", "s4":
			n, err := strconv.ParseUint(v, 10, 16)
			if err != nil || n > 9000 || k == "jc" && n > 128 {
				return fmt.Errorf("invalid %s", k)
			}
			sizes[k] = int(n)
			p.lines = append(p.lines, strings.ToUpper(k[:1])+k[1:]+" = "+strconv.Itoa(int(n)))
		case "header_protection_key":
			if _, err := p.key("HeaderProtectionKey", v); err != nil {
				return fmt.Errorf("invalid HeaderProtectionKey")
			}
			p.useGo("HeaderProtectionKey")
		case "disable_cookies", "random_trailers":
			if v != "true" && v != "false" {
				return fmt.Errorf("invalid %s", k)
			}
			p.useGo(k)
		default:
			var r device.UintRange
			if r.FromString(v) != nil || r.Lo() == 0 && r.Hi() == 1<<32-1 {
				return fmt.Errorf("invalid %s", k)
			}
			switch k {
			case "h1", "h2", "h3", "h4":
				if r.Lo() == 0 {
					p.useGo(k)
				}
				p.lines = append(p.lines, "H"+k[1:]+" = "+r.ToString())
			case "content_padding_addition":
				padding = r.Hi()
				p.useGo(k)
			default:
				p.useGo(k)
			}
		}
	}
	// SendHandshakeInitiation appends each configured chain (even if it
	// expands to zero bytes), junk and the handshake to one StdNetBind batch.
	if sizes["jc"]+chains+1 > conn.IdealBatchSize {
		return fmt.Errorf("invalid Jc with I1-I5")
	}
	if err := validateOptions(opts, sizes); err != nil {
		return err
	}
	// The kernel chooses an inclusive random size for every junk packet.
	// Never infer a missing maximum from the minimum.
	if sizes["jc"] > 100 || sizes["jc"] > 0 && (sizes["jmin"] < 200 || sizes["jmax"] > 950) {
		p.useGo("Jc/Jmin/Jmax")
	}
	if sizes["jc"] == 0 && (sizes["jmin"] != 0 || sizes["jmax"] != 0) {
		p.useGo("Jmin/Jmax")
	}
	for i, base := range []int{148, 92, 64, mtu + 32} {
		k := "s" + strconv.Itoa(i+1)
		size := uint64(base + sizes[k])
		if i == 3 {
			size += uint64(padding)
		}
		if size > 65507 {
			return fmt.Errorf("invalid MTU, %s or content_padding_addition", k)
		}
		if sizes[k] > modulePadding[i] || size > 1472 {
			p.useGo("MTU/" + k)
		}
	}
	return nil
}

// I-packets in amneziawg-go are expanded with a nil source. Thus d and ds
// add no bytes, dz contributes its width, and t is a four-byte timestamp.
func packet(s string) (string, int, bool, error) {
	var b strings.Builder
	total := 0
	compatible := true
	tags := 0
	bad := fmt.Errorf("invalid packet")
	for s != "" {
		tags++
		tag, rest, ok := strings.Cut(s, ">")
		if !ok || !strings.HasPrefix(tag, "<") {
			return "", 0, false, bad
		}
		fields := strings.Fields(tag[1:])
		if len(fields) == 0 {
			return "", 0, false, bad
		}
		switch fields[0] {
		case "t", "d", "ds":
			// Go ignores a single argument for these tags. Keep that legacy
			// syntax out of setconf and reject delimiters or extra fields.
			if len(fields) == 2 && !strings.ContainsAny(fields[1], "<>=[]#;") {
				compatible = false
			} else if len(fields) != 1 {
				return "", 0, false, bad
			}
			if fields[0] == "t" {
				total += 4
				b.WriteString("<t>")
			} else {
				compatible = false
			}
		case "b":
			if len(fields) != 2 {
				return "", 0, false, bad
			}
			data, err := hex.DecodeString(strings.TrimPrefix(fields[1], "0x"))
			if err != nil || len(data) == 0 {
				return "", 0, false, bad
			}
			total += len(data)
			fmt.Fprintf(&b, "<b 0x%x>", data)
		case "r", "rc", "rd", "dz":
			if len(fields) != 2 {
				return "", 0, false, bad
			}
			n, err := strconv.ParseUint(fields[1], 10, 16)
			if err != nil || n > 9000 {
				return "", 0, false, bad
			}
			if fields[0] == "dz" || n == 0 {
				compatible = false
			}
			total += int(n)
			fmt.Fprintf(&b, "<%s %d>", fields[0], n)
		default:
			return "", 0, false, bad
		}
		if total > 65507 {
			return "", 0, false, bad
		}
		s = strings.TrimSpace(rest)
	}
	return b.String(), total, compatible && tags <= maxSpecTags, nil
}
