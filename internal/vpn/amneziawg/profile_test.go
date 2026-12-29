package amneziawg

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

func synthetic(options string) string {
	return "[Interface]\nPrivateKey=" + key32(1) + "\nAddress=192.0.2.1/32\n" + options +
		"[Peer]\nPublicKey=" + key32(2) + "\nPresharedKey=" + key32(3) + "\nEndpoint=198.51.100.1:51820\nAllowedIPs=192.0.2.0/24, ::/0\nPersistentKeepalive=25\n"
}

func parsed(t testing.TB, options string) vpn.NodeConfig {
	t.Helper()
	n, s, err := Parse("", []byte(synthetic(options)))
	if err != nil {
		t.Fatal(err)
	}
	return ToNodeConfig(n.Endpoint, s)
}

func TestCanonicalAWG(t *testing.T) {
	c := parsed(t, "S4=017\nJmin=0200\nJc=0056\nJmax=950\nH1=0100-200\nI1=<b FFaa> <r 001><t>\nI2=\n")
	b, why, err := PrepareAWG(c)
	defer clear(b)
	want := fmt.Sprintf("[Interface]\nPrivateKey = %s\nFwMark = %d\nJc = 56\nJmin = 200\nJmax = 950\nS4 = 17\nH1 = 100-200\nI1 = <b 0xffaa><r 1><t>\n\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nEndpoint = 198.51.100.1:51820\nAllowedIPs = 192.0.2.0/24, ::/0\nPersistentKeepalive = 25\n", key32(1), vpn.BypassMark, key32(2), key32(3))
	if err != nil || why != "" || string(b) != want {
		t.Fatal("unexpected setconf record")
	}
}

func TestInvalidAtImportAndStart(t *testing.T) {
	for _, tc := range []struct{ k, v string }{
		{"jc", "129"},
		{"jc", "-1"},
		{"jc", "18446744073709551616"},
		{"jmin", "1"},
		{"jmin", "-1"},
		{"jmax", "65536"},
		{"jmax", "NaN"},
		{"s1", "9001"},
		{"s2", "-1"},
		{"s3", "x"},
		{"s4", "65536"},
		{"h1", "2"},
		{"h2", "3-9"},
		{"h3", "9-8"},
		{"h4", "4294967296"},
		{"h1", "0-4294967295"},
		{"i1", "<b 0x>"},
		{"i1", "<b 0x1>"},
		{"i1", "<b 0xff extra>"},
		{"i1", "<t extra field>"},
		{"i1", "<t>tail"},
		{"i1", "x<r 1>"},
		{"i2", "<d extra=field>"},
		{"i3", "<ds <t>"},
		{"i4", "<dz>"},
		{"i4", "<rc -1>"},
		{"i4", "<rd 9001>"},
		{"i5", "<r 99999999999999999999>"},
		{"i5", strings.Repeat("<r 9000>", 8)},
		{"i3", "<c>"},
		{"i2", "<r 4> <unknown>"},
		{"header_protection_key", key32(5)},
		{"content_padding_addition", "4294967295"},
		{"rekey_after_time", "4-2"},
		{"rekey_timeout", "7-5"},
		{"reject_after_time", "-1"},
		{"max_handshake_attempts", "4294967296"},
		{"keepalive_timeout", "1-2-3"},
		{"random_trailers", "unknown"},
		{"disable_cookies", "1x"},
	} {
		if _, _, err := Parse("", []byte(synthetic(tc.k+"="+tc.v+"\n"))); err == nil {
			t.Errorf("%s accepted at import", tc.k)
		}
		c := parsed(t, "")
		c.Obfuscation[tc.k] = tc.v
		invalid(t, c)
	}
	for _, line := range []string{"RelayPath=x", "FwMark=invalid", "S1=1\ns1=2", "ListenPort=70000", "Address=x", "MTU=+576", "Jmin=10\nJmax=9"} {
		if _, _, err := Parse("", []byte(synthetic(line+"\n"))); err == nil {
			t.Fatal("invalid interface input accepted")
		}
	}
	for _, f := range []func(*vpn.NodeConfig){
		func(c *vpn.NodeConfig) { c.PrivateKey = key32(0) },
		func(c *vpn.NodeConfig) { c.PeerPublicKey = "hidden" },
		func(c *vpn.NodeConfig) { c.PresharedKey = key32(3) + "\r\n" },
		func(c *vpn.NodeConfig) { c.Address = "192.0.2.1/33" },
		func(c *vpn.NodeConfig) { c.DNS = []string{"hidden\nI1=x"} },
		func(c *vpn.NodeConfig) { c.AllowedIPs = []string{"::/129"} },
		func(c *vpn.NodeConfig) { c.Endpoint = "hidden:65536" },
		func(c *vpn.NodeConfig) { c.Endpoint = "bad..host:1" },
		func(c *vpn.NodeConfig) { c.Endpoint = "hidden:0" },
		func(c *vpn.NodeConfig) { c.Endpoint = "hidden\nFwMark=1:1" },
		func(c *vpn.NodeConfig) { c.MTU = -1 },
		func(c *vpn.NodeConfig) { c.MTU = 9001 },
		func(c *vpn.NodeConfig) { c.PersistentKeepalive = -1 },
		func(c *vpn.NodeConfig) { c.PersistentKeepaliveRange = "1-2" },
		func(c *vpn.NodeConfig) { c.Obfuscation["i5"] = "<t>\n[Peer]" },
		func(c *vpn.NodeConfig) { c.Obfuscation["hidden"] = "1" },
		func(c *vpn.NodeConfig) {
			c.Obfuscation["jmin"] = "200"
			c.Obfuscation["jmax"] = "100"
		},
	} {
		c := parsed(t, "")
		f(&c)
		invalid(t, c)
	}
}

func invalid(t testing.TB, c vpn.NodeConfig) {
	t.Helper()
	b, why, err := PrepareAWG(c)
	if Validate(c) == nil || err == nil || why != "" || b != nil || strings.Contains(err.Error(), "hidden") {
		t.Fatal("invalid stored record accepted or disclosed")
	}
}

func TestGoOnlyAndBoundaries(t *testing.T) {
	edge := "<b 0x" + strings.Repeat("ab", 1182) + "><r 18>"
	five := "I1=" + edge + "\nI2=<r 75>\nI3=<r 75>\nI4=<r 75>\nI5=<r 75>\n"
	for _, tc := range []struct {
		opts   string
		module bool
	}{
		{"", true},
		{five, true},
		{strings.Replace(five, "I5=<r 75>", "I5=<r 76>", 1), false},
		{strings.Replace(five, "<r 18>", "<r 19>", 1), false},
		{strings.Replace(five, "I2=<r", "I2=<rc", 1), false},
		{"I1=<r 1201>\n", false},
		{"I1=<d><ds><dz 2>\n", false},
		{"I2=<r 9000><r 9000>\n", false},
		{"Jc=127\nJmin=200\nJmax=950\n", false},
		{"Jc=100\nJmin=200\nJmax=950\n", true},
		{"Jc=56\n", false},
		{"RandomTrailers=on\n", false},
		{"DisableCookies=off\n", false},
		{timers, false},
		{"MTU=1423\nS4=17\n", true},
		{"MTU=1424\nS4=17\n", false},
		{"HeaderProtectionKey=" + key32(4) + "\nS1=12\nS2=12\nS3=12\nS4=12\n", false},
	} {
		c := parsed(t, tc.opts)
		b, why, err := PrepareAWG(c)
		if err != nil || (b != nil) != tc.module || (why == "") != tc.module {
			t.Fatal("wrong eligibility")
		}
		if _, err := uapiConfig(c); err != nil {
			t.Fatal("Go configuration rejected")
		}
		clear(b)
	}
}

func FuzzPrepareAWG(f *testing.F) {
	for _, s := range []string{"<b 0x01><r 10>", "<t>\r\n[Peer]", "<t><dz 2>", "<rc 17>", "1", "4294967296", "18446744073709551616", "1-5", "2\x00"} {
		for i := byte(0); i < 6; i++ {
			f.Add(i, s)
		}
	}
	f.Fuzz(func(t *testing.T, i byte, v string) {
		if len(v) > 65536 {
			return
		}
		c := parsed(t, "")
		field := []string{"i1", "jmin", "h1", "s4", "jc", "jmax"}[i%6]
		if !strings.ContainsAny(v, "\r\n") {
			n, s, e := Parse("", []byte(synthetic(field+"="+v+"\n")))
			if e == nil {
				imported := ToNodeConfig(n.Endpoint, s)
				if Validate(imported) != nil {
					t.Fatal("import bypassed validation")
				}
			}
		}
		c.Obfuscation[field] = v
		b, reason, err := PrepareAWG(c)
		defer clear(b)
		if (err == nil) != (Validate(c) == nil) {
			t.Fatal("inconsistent validation")
		}
		if err != nil || reason != "" {
			if b != nil || err != nil && reason != "" {
				t.Fatal("mixed outcomes")
			}
			return
		}
		if len(b) > maxRecord || bytes.ContainsAny(b, "\r\x00") || bytes.Count(b, []byte("[Peer]")) != 1 || bytes.Count(b, []byte("[Interface]")) != 1 {
			t.Fatal("unsafe record")
		}
		// Recover the profile fields and require byte-for-byte stable serialization.
		raw := strings.Replace(string(b), fmt.Sprintf("FwMark = %d", vpn.BypassMark), "Address = "+c.Address, 1)
		n, s, e := Parse("", []byte(raw))
		if e != nil || len(n.Warnings) > 0 {
			t.Fatal("record cannot be parsed")
		}
		again, why, e := PrepareAWG(ToNodeConfig(n.Endpoint, s))
		defer clear(again)
		if e != nil || why != "" || !bytes.Equal(b, again) {
			t.Fatal("unstable record")
		}
	})
}

func TestRecordBudget(t *testing.T) {
	c := parsed(t, "Jc=100\nJmin=200\nJmax=950\nS1=41\nS2=73\nS3=29\nS4=17\nH1=1000000000-1099999999\nH2=2000000000-2099999999\nH3=3000000000-3099999999\nH4=4000000000-4099999999\nI1=<b 0x"+strings.Repeat("ab", 1197)+">\n")
	c.AllowedIPs = []string{"2001:db8:1111:2222:3333:4444:5555:6666/128", "2001:db8:1111:2222:3333:4444:5555:7777/128"}
	b, reason, err := PrepareAWG(c)
	if b != nil || reason != "awg configuration size" || err != nil {
		t.Fatal("record cap bypassed")
	}
}

func TestGoOnlyDataTags(t *testing.T) {
	e, c := livePair(t, "I1=<b 0x11><d><ds><dz 2>\n", "")
	exchange(t, e, c)
}

func TestInitiationBatch(t *testing.T) {
	for _, tc := range []struct {
		chains string
		limit  int
	}{
		{"", 127}, {"I1=\nI2=\n", 127}, {"I5=<r 5>\n", 126}, {"I2=<d>\n", 126},
		{"I1=<t>\nI2=<r 2>\nI3=<d>\nI4=<r 0>\nI5=<dz 2>\n", 122},
	} {
		c := parsed(t, fmt.Sprintf("Jc=%d\nJmin=200\nJmax=950\n%s", tc.limit, tc.chains))
		c.Obfuscation["jc"] = fmt.Sprint(tc.limit + 1)
		invalid(t, c)
		raw := synthetic(fmt.Sprintf("Jc=%d\n%s", tc.limit+1, tc.chains))
		if _, _, err := Parse("", []byte(raw)); err == nil || !strings.Contains(err.Error(), "Jc") {
			t.Fatal("oversized initiation accepted")
		}
	}
}

func TestGoCompatibility(t *testing.T) {
	for _, raw := range []string{
		synthetic("DNS=192.0.2.2,corp.example,192.0.2.3/32,::,fe80::1%test\n"),
		synthetic("KeepaliveTimeout=0-15\nRekeyTimeout=0-7\nMaxHandshakeAttempts=0-20\n"),
		synthetic("I1=<b 0x01><t 4>\n"),
		strings.Replace(synthetic(""), "198.51.100.1", "router_a.example", 1),
		strings.Replace(synthetic(""), "Keepalive=25", "Keepalive=0-30", 1),
		strings.Replace(synthetic(""), key32(3), key32(0), 1),
		strings.Replace(synthetic(""), key32(1), key32(1)[:42]+"F=", 1),
	} {
		n, s, err := Parse("", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		c := ToNodeConfig(n.Endpoint, s)
		b, reason, err := PrepareAWG(c)
		if err != nil || b != nil || reason == "" {
			t.Fatal("legacy option reached module")
		}
		if len(c.DNS) > 0 && (len(n.Warnings) == 0 || len(parseAddrs(c.DNS)) != 1) {
			t.Fatal("resolver not skipped")
		}
	}
}

func TestIgnoredLegacyFields(t *testing.T) {
	raw := synthetic("ListenPort=off\nFwMark=123\nPersistentKeepalive=42\n")
	raw += "AdvancedSecurity=off\nJc=42\nDNS=corp.example\nMTU=1400\n"
	raw = strings.NewReplacer("[Peer]", "[[Peer]]", "/32\n", "/32,\n", "PresharedKey="+key32(3), "PresharedKey=", "AllowedIPs=192.0.2.0/24, ::/0", "AllowedIPs=").Replace(raw)
	n, s, err := Parse("", []byte(raw))
	if err != nil || len(n.Warnings) < 10 || s.MTU != 0 || len(s.DNS) != 0 || len(s.Obfuscation) != 0 || s.PersistentKeepalive != 25 || len(s.AllowedIPs) != 0 || s.PresharedKey != "" {
		t.Fatal("ignored fields changed settings")
	}
	b, _, err := PrepareAWG(ToNodeConfig(n.Endpoint, s))
	defer clear(b)
	if err != nil || bytes.Contains(b, []byte("123")) || bytes.Contains(b, []byte("corp.example")) {
		t.Fatal("ignored value serialized")
	}
	for _, opt := range []string{"RelayKey=x", "RelayPath=x", "AdvancedSecurity=unknown"} {
		if _, _, err := Parse("", []byte(synthetic(opt+"\n"))); err == nil {
			t.Fatal("unsupported relay or security accepted")
		}
	}
}

func FuzzBatch(f *testing.F) {
	for i := byte(0); i <= 5; i++ {
		f.Add(uint16(127-i), byte(1<<i)-1)
		f.Add(uint16(128-i), byte(1<<i)-1)
	}
	f.Fuzz(func(t *testing.T, jc uint16, mask byte) {
		c := parsed(t, "")
		c.Obfuscation["jc"] = fmt.Sprint(jc)
		count := int(jc) + 1
		for i, name := range []string{"i1", "i2", "i3", "i4", "i5"} {
			if mask&(1<<i) != 0 {
				count++
				c.Obfuscation[name] = "<t>"
			} else {
				c.Obfuscation[name] = ""
			}
		}
		b, _, err := PrepareAWG(c)
		defer clear(b)
		if (err == nil) != (count <= 128) || err != nil && b != nil {
			t.Fatal("batch guard mismatch")
		}
	})
}

func TestLegacyOptionsStayOnGo(t *testing.T) {
	for _, opts := range []string{"RekeyAfterTime=0-120\n", "RejectAfterTime=0-180\n", "I1=<t 10>\n", "I2=<d 4>\n", "I3=<ds x>\n"} {
		cfg := parsed(t, opts)
		if b, reason, err := PrepareAWG(cfg); err != nil || b != nil || reason == "" {
			t.Fatal("expected Go-only profile")
		}
	}
	raw := synthetic("FwMark=\nPublicKey=ignored\nEndpoint=ignored\n") + "AdvancedSecurity=on\nTable=auto\nListenPort=123\n"
	raw = strings.Replace(raw, "/32\n", "/32, unavailable\n", 1)
	n, s, err := Parse("", []byte(raw))
	if err != nil || len(n.Warnings) != 7 || len(s.Obfuscation) != 0 {
		t.Fatal("lost compatibility warning")
	}
	cfg := ToNodeConfig(n.Endpoint, s)
	cfg.IgnoredOptions = true
	if b, reason, err := PrepareAWG(cfg); err != nil || b != nil || reason == "" {
		t.Fatal("ignored settings eligible for module")
	}
	if _, _, err := Parse("", []byte(strings.Replace(raw, "192.0.2.1/32", "bad", 1))); err == nil {
		t.Fatal("invalid primary address accepted")
	}
}

func TestAddressFamilies(t *testing.T) {
	const v4, v6 = "192.0.2.1/32", "2001:db8::1/128"
	for _, tc := range []struct {
		list, first, other string
		ignored            bool
	}{
		{v4, v4, "", false},
		{v6, v6, "", false},
		{v6 + ", " + v4, v6, v4, false},
		{v4 + ", " + v6, v4, v6, false},
		{"bad," + v6 + ",2001:db8::2," + v4, v6, v4, true},
		{v4 + ",192.0.2.2,bad," + v6, v4, v6, true},
		{v4 + ",bad", v4, "", true},
	} {
		n, s, err := Parse("", []byte(strings.Replace(synthetic(""), v4, tc.list, 1)))
		if err != nil || s.Address != tc.first || s.OtherAddress != tc.other || (len(n.Warnings) > 0) != tc.ignored {
			t.Errorf("unexpected selection for %q", tc.list)
			continue
		}
		c := ToNodeConfig(n.Endpoint, s)
		c.IgnoredOptions = len(n.Warnings) > 0
		b, reason, err := PrepareAWG(c)
		clear(b)
		if err != nil || (reason != "") != tc.ignored {
			t.Error("unexpected module decision")
		}
		cmds := AddressCommands(c, "awg0")
		if (len(cmds) == 2) != (tc.other != "") || cmds[0][2] != tc.first || len(cmds) > 1 && cmds[1][2] != tc.other || len(localAddresses(c)) != len(cmds) {
			t.Error("inconsistent addresses")
		}
		for _, bad := range []string{tc.first, "invalid", "::/0", "::ffff:192.0.2.3", "2001:db8::1/129"} {
			c.OtherAddress = bad
			invalid(t, c)
		}
	}
}
