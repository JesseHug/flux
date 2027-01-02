package kernel

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestTsubasaCatalogAndDownload(t *testing.T) {
	info, ok := Lookup(TypeTsubasa)
	if !ok || !info.Implemented || info.Name != "Tsubasa" || info.ReleaseRepo != "AFK-in-RL/tsubasa" {
		t.Fatalf("unexpected tsubasa catalog entry: %+v ok=%v", info, ok)
	}
	spec, err := ResolveDownload(info, "314.72", "")
	if err != nil {
		t.Fatalf("ResolveDownload: %v", err)
	}
	if spec["url"] != "https://github.com/AFK-in-RL/tsubasa/releases/download/v314.72/tsubasa-314.72-linux-{ARCH}.tar.gz" ||
		spec["archive"] != "tar.gz" || spec["binName"] != "tsubasa-tun" {
		t.Fatalf("unexpected download spec: %+v", spec)
	}
	gh, _ := spec["github"].(map[string]interface{})
	if gh["repo"] != "AFK-in-RL/tsubasa" || gh["tag"] != "v314.72" || gh["asset"] != "tsubasa-{VERSION}-linux-{ARCH}.tar.gz" {
		t.Fatalf("unexpected github metadata: %+v", gh)
	}
}

func TestTsubasaNormalizeAndValidate(t *testing.T) {
	in := Inbound{
		ID:       10,
		Protocol: ProtocolTsubasa,
		Port:     15300,
	}
	if err := Normalize(TypeTsubasa, &in); err != nil {
		t.Fatalf("Normalize default: %v", err)
	}
	if in.Settings.Password == "" || in.Settings.TsubasaTunAddr != DefaultTsubasaTunAddr {
		t.Fatalf("unexpected defaults: %+v", in.Settings)
	}
	if in.Transport.Type != TransportUDP || in.Network() != "udp" {
		t.Fatalf("unexpected default transport/network: %s / %s", in.Transport.Type, in.Network())
	}
	if !in.SupportsUsers() {
		t.Fatal("tsubasa must support multi-user peers")
	}

	autoIn := Inbound{
		ID:        11,
		Protocol:  ProtocolTsubasa,
		Port:      443,
		Transport: Transport{Type: TransportAuto},
		Settings: Settings{
			Password:        "strong-secret-key",
			TsubasaTunAddr:  "10.9.5.1/24,fd09:5::1/64",
			TsubasaLook:     "quic",
			TsubasaLookSite: "www.example.org:443",
			TsubasaSNI:      "cdn.example.org",
			TsubasaMaxRate:  "200M",
			TsubasaAlso:     "2001:db8::1,198.51.100.2:8443",
			TsubasaExtra:    "idle = \"5m\"\n# comment\nconn-window = \"128M\"",
		},
	}
	if err := Normalize(TypeTsubasa, &autoIn); err != nil {
		t.Fatalf("Normalize auto: %v", err)
	}
	if autoIn.Network() != "tcp,udp" {
		t.Fatalf("expected tcp,udp for auto transport, got %s", autoIn.Network())
	}

	for _, tc := range []struct {
		name string
		in   Inbound
	}{
		{"short password", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{Password: "123"}}},
		{"bad tunAddr", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{TsubasaTunAddr: "fd09::1/64"}}},
		{"small subnet", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{TsubasaTunAddr: "10.9.0.1/30"}}},
		{"bad look", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{TsubasaLook: "tls"}}},
		{"bad lookSite", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{TsubasaLookSite: "example.org"}}},
		{"bad sni", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{TsubasaSNI: "1.2.3.4"}}},
		{"bad maxRate", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{TsubasaMaxRate: "fast"}}},
		{"bad also", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{TsubasaAlso: "example.org"}}},
		{"reserved extra", Inbound{Protocol: ProtocolTsubasa, Port: 15300, Settings: Settings{TsubasaExtra: "firewall = true"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Normalize(TypeTsubasa, &tc.in); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestTsubasaRenderAndMultiUser(t *testing.T) {
	in := Inbound{
		ID:        7,
		Protocol:  ProtocolTsubasa,
		Listen:    "::",
		Port:      15300,
		Transport: Transport{Type: TransportAuto},
		Settings: Settings{
			Password:        "owner-password-123",
			TsubasaTunAddr:  "10.9.1.1/24,fd09:1::1/64",
			TsubasaLook:     "quic",
			TsubasaLookSite: "www.example.org:443",
			TsubasaMaxRate:  "100M",
			TsubasaExtra:    `idle = "5m"`,
		},
		Users: []User{
			{ID: 2, Password: "owner-password-123"}, // collides with owner; must be disambiguated
			{ID: 1, Password: "user1-password-abc"},
		},
	}
	if err := Normalize(TypeTsubasa, &in); err != nil {
		t.Fatal(err)
	}
	rendered, err := Render(TypeTsubasa, []Inbound{in})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if len(rendered.UserMarks) != 0 {
		t.Fatalf("tsubasa must not emit nft user marks: %+v", rendered.UserMarks)
	}
	if len(rendered.Files) != 2 || len(rendered.Processes) != 1 {
		t.Fatalf("unexpected render output: files=%d procs=%d", len(rendered.Files), len(rendered.Processes))
	}
	exitConf := rendered.Files[0].Content
	for _, want := range []string{
		`mode = "server"`,
		`listen = ":15300"`,
		`tun = "tsub7"`,
		`tun-addr = "10.9.1.1/24,fd09:1::1/64"`,
		"gateway = true",
		"streams = true",
		"fec = true",
		"multi = true",
		"firewall = false",
		`transport = "auto"`,
		`look = "quic"`,
		`look-site = "www.example.org:443"`,
		`max-rate = "100M"`,
		`idle = "5m"`,
	} {
		if !strings.Contains(exitConf, want) {
			t.Errorf("exit.toml missing %q:\n%s", want, exitConf)
		}
	}
	peersConf := rendered.Files[1].Content
	for _, want := range []string{
		"[default]\npassword = \"owner-password-123\"\nips = [\"10.9.1.2\", \"fd09:1::2\"]",
		"[u1]\npassword = \"user1-password-abc\"\nips = [\"10.9.1.3\", \"fd09:1::3\"]",
		"[u2]\npassword = \"owner-password-123-u2\"\nips = [\"10.9.1.4\", \"fd09:1::4\"]",
	} {
		if !strings.Contains(peersConf, want) {
			t.Errorf("peers.toml missing %q:\n%s", want, peersConf)
		}
	}
	proc := rendered.Processes[0]
	if proc.Name != "tsubasa-7" || !strings.Contains(strings.Join(proc.Args, " "), "unix:{RUN_DIR}/tsubasa-7.sock") {
		t.Fatalf("unexpected process spec: %+v", proc)
	}

	// Over 63 subscription users (64 total including [default]) must fail.
	tooMany := in
	tooMany.Users = make([]User, TsubasaMaxPeers)
	for i := range tooMany.Users {
		tooMany.Users[i] = User{ID: int64(i + 1), Password: fmt.Sprintf("pw-%d-secret", i+1)}
	}
	if _, err := Render(TypeTsubasa, []Inbound{tooMany}); err == nil {
		t.Fatal("expected error when peers exceed 64")
	}
}

func TestTsubasaShareSubscriptionAndImportRoundTrip(t *testing.T) {
	in := Inbound{
		ID:        1,
		Protocol:  ProtocolTsubasa,
		Port:      15300,
		Transport: Transport{Type: TransportAuto},
		Settings: Settings{
			Password:        "owner-pw-1234",
			TsubasaTunAddr:  "10.9.2.1/24",
			TsubasaLook:     "quic",
			TsubasaLookSite: "www.example.org:443",
			TsubasaAlso:     "2001:db8::1",
		},
	}
	if err := Normalize(TypeTsubasa, &in); err != nil {
		t.Fatal(err)
	}
	u := User{ID: 3, Password: "user3-pw-5678"}
	userIn := in.ForUser(u)
	ep := Endpoint{Name: "JP-Tsubasa", Host: "198.51.100.10", Port: 15300, Inbound: userIn, Direct: true}

	uri, ok := ShareURI(ep)
	if !ok {
		t.Fatal("ShareURI returned false for tsubasa")
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse uri %q: %v", uri, err)
	}
	if parsed.Scheme != "tsubasa" || parsed.User.Username() != "user3-pw-5678" || parsed.Fragment != "JP-Tsubasa" {
		t.Fatalf("unexpected uri: %s", uri)
	}
	q := parsed.Query()
	if q.Get("transport") != "faketcp-auto" || q.Get("look") != "quic" || q.Get("hello") != "browser" ||
		q.Get("sni") != "www.example.org" || q.Get("obfs") != "" || q.Get("ip") != "10.9.2.5/24" || q.Get("also") != "2001:db8::1" {
		t.Fatalf("unexpected query params in %s", uri)
	}

	// Plain obfs mode (no look).
	plainIn := in
	plainIn.Transport.Type = TransportUDP
	plainIn.Settings.TsubasaLook = ""
	plainIn.Settings.TsubasaLookSite = ""
	plainURI, _ := ShareURI(Endpoint{Name: "Plain", Host: "198.51.100.10", Port: 15300, Inbound: plainIn, Direct: true})
	if !strings.Contains(plainURI, "obfs=tls") || strings.Contains(plainURI, "look=") || strings.Contains(plainURI, "transport=") {
		t.Fatalf("unexpected plain uri: %s", plainURI)
	}

	// Format detection & filtering.
	if FormatForUserAgent("yamabiko/1.0") != FormatTsubasa {
		t.Fatalf("expected FormatTsubasa for yamabiko UA")
	}
	otherEp := Endpoint{
		Name:    "VLESS",
		Host:    "198.51.100.11",
		Port:    443,
		Inbound: Inbound{Protocol: ProtocolVLESS, Transport: Transport{Type: TransportTCP}, Security: Security{Type: SecurityNone}, Settings: Settings{UUID: NewUUID()}},
	}
	tsubBody, _, err := Subscription(FormatTsubasa, []Endpoint{ep, otherEp}, SubOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tsubBody, "tsubasa://") || strings.Contains(tsubBody, "vless://") {
		t.Fatalf("FormatTsubasa body wrong: %s", tsubBody)
	}
	b64Body, _, err := Subscription(FormatBase64, []Endpoint{ep, otherEp}, SubOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rawB64, _ := base64.StdEncoding.DecodeString(b64Body)
	if !strings.Contains(string(rawB64), "tsubasa://") {
		t.Fatalf("FormatBase64 missing tsubasa link: %s", rawB64)
	}
	// Clash / Mihomo exports Tsubasa using the Mihomo Alpha schema.
	clashBody, _, err := Subscription(FormatClash, []Endpoint{ep}, SubOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`type: "tsubasa"`,
		`password: "user3-pw-5678"`,
		`udp: true`,
		`fec: true`,
		`look: "quic"`,
		`hello: "browser"`,
		`look-name: "www.example.org"`,
		`also:`,
		`- "2001:db8::1"`,
	} {
		if !strings.Contains(clashBody, want) {
			t.Fatalf("FormatClash missing %q:\n%s", want, clashBody)
		}
	}
	if strings.Contains(clashBody, "obfs:") {
		t.Fatalf("FormatClash must not emit obfs alongside look=quic:\n%s", clashBody)
	}
	plainClash, _, err := Subscription(FormatClash, []Endpoint{{Name: "Plain", Host: "198.51.100.10", Port: 15300, Inbound: plainIn, Direct: true}}, SubOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plainClash, "obfs: true") || strings.Contains(plainClash, "look:") {
		t.Fatalf("plain FormatClash unexpected:\n%s", plainClash)
	}

	// Non-Mihomo clients continue to filter out Tsubasa.
	for _, fmtName := range []string{FormatStash, FormatSingbox, FormatSurge, FormatShadowrocket, FormatLoon, FormatQX} {
		body, _, err := Subscription(fmtName, []Endpoint{ep}, SubOptions{})
		if err != nil {
			t.Fatalf("%s: %v", fmtName, err)
		}
		if strings.Contains(body, "JP-Tsubasa") || strings.Contains(body, "tsubasa") {
			t.Fatalf("%s must filter out tsubasa, got:\n%s", fmtName, body)
		}
	}

	// Import & round-trip (URI -> Clash, and Clash YAML -> URI).
	nodes, errs := ParseImport(uri)
	if len(errs) > 0 || len(nodes) != 1 {
		t.Fatalf("ParseImport failed: nodes=%v errs=%v", nodes, errs)
	}
	if ProxyProtocol(nodes[0].Proxy) != ProtocolTsubasa {
		t.Fatalf("unexpected protocol: %s", ProxyProtocol(nodes[0].Proxy))
	}
	importedEp := Endpoint{Name: nodes[0].Name, Host: nodes[0].Host, Port: nodes[0].Port, Proxy: nodes[0].Proxy}
	rebuilt, ok := ShareURI(importedEp)
	if !ok || !strings.HasPrefix(rebuilt, "tsubasa://") || !strings.Contains(rebuilt, "look=quic") {
		t.Fatalf("round-trip uri wrong: %q ok=%v", rebuilt, ok)
	}
	importedClash, _, err := Subscription(FormatClash, []Endpoint{importedEp}, SubOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`type: "tsubasa"`, `look: "quic"`, `hello: "browser"`, `look-name: "www.example.org"`, `also:`} {
		if !strings.Contains(importedClash, want) {
			t.Fatalf("imported Clash missing %q:\n%s", want, importedClash)
		}
	}
	if strings.Contains(importedClash, "ip:") || strings.Contains(importedClash, "transport:") {
		t.Fatalf("imported Clash must strip uri-only keys:\n%s", importedClash)
	}
	// Unsupported imported forms (via chain, pure faketcp) are skipped in Clash.
	for _, rawSkip := range []string{
		"tsubasa://pw@198.51.100.12:15300?via=relaypw#Via-Node",
		"tsubasa://pw@198.51.100.13:15300?transport=faketcp#FakeTCP-Node",
	} {
		skipNodes, skipErrs := ParseImport(rawSkip)
		if len(skipErrs) > 0 || len(skipNodes) != 1 {
			t.Fatalf("ParseImport %s failed: %v", rawSkip, skipErrs)
		}
		if _, ok := ClashProxy(Endpoint{Name: skipNodes[0].Name, Host: skipNodes[0].Host, Port: skipNodes[0].Port, Proxy: skipNodes[0].Proxy}); ok {
			t.Fatalf("ClashProxy must skip %s", rawSkip)
		}
	}
	yamlImport := "proxies:\n  - name: YAML-Tsubasa\n    type: tsubasa\n    server: 198.51.100.20\n    port: 15300\n    password: yaml-pw-1234\n    udp: true\n    fec: true\n    obfs: true\n    also:\n      - 2001:db8::2\n"
	yamlNodes, yamlErrs := ParseImport(yamlImport)
	if len(yamlErrs) > 0 || len(yamlNodes) != 1 {
		t.Fatalf("ParseImport YAML failed: nodes=%v errs=%v", yamlNodes, yamlErrs)
	}
	yamlURI, ok := ShareURI(Endpoint{Name: yamlNodes[0].Name, Host: yamlNodes[0].Host, Port: yamlNodes[0].Port, Proxy: yamlNodes[0].Proxy})
	if !ok || !strings.Contains(yamlURI, "obfs=tls") || !strings.Contains(yamlURI, "also=2001%3Adb8%3A%3A2") {
		t.Fatalf("YAML -> URI round-trip wrong: %q ok=%v", yamlURI, ok)
	}
}
