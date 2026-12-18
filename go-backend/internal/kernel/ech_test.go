package kernel

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
)

func TestGenerateAndParseECHKeySetAndRealTLS13Handshake(t *testing.T) {
	keysB64, cfgListB64, err := GenerateECHKeySet("public.example.com")
	if err != nil {
		t.Fatalf("GenerateECHKeySet: %v", err)
	}
	canonKeys, canonCfg, pub, echKeys, err := ParseECHServerKeys(keysB64)
	if err != nil {
		t.Fatalf("ParseECHServerKeys: %v", err)
	}
	if canonKeys != keysB64 || canonCfg != cfgListB64 || pub != "public.example.com" || len(echKeys) != 1 {
		t.Fatalf("round-trip mismatch: keysMatch=%v cfgMatch=%v pub=%q len=%d",
			canonKeys == keysB64, canonCfg == cfgListB64, pub, len(echKeys))
	}

	keysPEM := ECHServerKeysPEM(keysB64)
	if !strings.Contains(keysPEM, "BEGIN ECH KEYS") {
		t.Fatalf("unexpected keys PEM: %s", keysPEM)
	}
	if _, cfgFromPEM, pubFromPEM, _, err := ParseECHServerKeys(keysPEM); err != nil || cfgFromPEM != cfgListB64 || pubFromPEM != "public.example.com" {
		t.Fatalf("PEM parse mismatch: err=%v cfgMatch=%v pub=%q", err, cfgFromPEM == cfgListB64, pubFromPEM)
	}

	cfgPEM := ECHConfigListPEM(cfgListB64)
	if parsedCfg, parsedPub, err := ParseECHConfigList(cfgPEM); err != nil || parsedCfg != cfgListB64 || parsedPub != "public.example.com" {
		t.Fatalf("config PEM parse mismatch: err=%v cfgMatch=%v pub=%q", err, parsedCfg == cfgListB64, parsedPub)
	}

	// Real Go 1.25 crypto/tls TLS 1.3 ECH handshake over net.Pipe().
	certPEM, keyPEM, err := SelfSignedCert("secret.example.com")
	if err != nil {
		t.Fatalf("SelfSignedCert: %v", err)
	}
	cert, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	block, _ := pem.Decode([]byte(certPEM))
	parsedCert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsedCert)

	rawCfgList, err := base64.StdEncoding.DecodeString(cfgListB64)
	if err != nil {
		t.Fatalf("DecodeString cfgList: %v", err)
	}

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	srvErr := make(chan error, 1)
	var srvSNI string
	var srvECH bool
	go func() {
		srv := tls.Server(serverConn, &tls.Config{
			MinVersion:               tls.VersionTLS13,
			Certificates:             []tls.Certificate{cert},
			EncryptedClientHelloKeys: echKeys,
		})
		if err := srv.Handshake(); err != nil {
			srvErr <- err
			return
		}
		st := srv.ConnectionState()
		srvSNI = st.ServerName
		srvECH = st.ECHAccepted
		_, _ = io.Copy(srv, srv)
		srvErr <- nil
	}()

	cli := tls.Client(clientConn, &tls.Config{
		MinVersion:                     tls.VersionTLS13,
		ServerName:                     "secret.example.com",
		RootCAs:                        pool,
		EncryptedClientHelloConfigList: rawCfgList,
	})
	if err := cli.Handshake(); err != nil {
		t.Fatalf("client ECH handshake failed: %v", err)
	}
	cliState := cli.ConnectionState()
	if !cliState.ECHAccepted {
		t.Fatal("client expected ECHAccepted=true")
	}
	_, _ = cli.Write([]byte("ping"))
	_ = cli.Close()
	if err := <-srvErr; err != nil {
		t.Fatalf("server ECH handshake failed: %v", err)
	}
	if !srvECH || srvSNI != "secret.example.com" {
		t.Fatalf("server expected ECHAccepted=true ServerName=secret.example.com, got ECHAccepted=%v ServerName=%q", srvECH, srvSNI)
	}
}

func TestECHRenderShareAndChainExports(t *testing.T) {
	in := Inbound{
		ID:       10,
		Protocol: ProtocolVLESS,
		Port:     443,
		Settings: Settings{UUID: testUUID},
		Transport: Transport{
			Type: TransportWS,
			Path: "/ech",
		},
		Security: Security{
			Type:          SecurityTLS,
			SNI:           "secret.example.com",
			CertMode:      CertModeSelf,
			ECHEnabled:    true,
			ECHPublicName: "public-front.example.com",
		},
	}
	if err := Normalize(TypeXray, &in); err != nil {
		t.Fatalf("Normalize(xray): %v", err)
	}
	if in.Security.ECHServerKeys == "" || in.Security.ECHConfigList == "" {
		t.Fatalf("expected auto-generated ECH keys and configList, got %+v", in.Security)
	}

	// Xray server render
	xrayRendered, err := Render(TypeXray, []Inbound{in})
	if err != nil {
		t.Fatalf("Render(xray): %v", err)
	}
	xrayRaw := xrayRendered.Files[0].Content
	if !strings.Contains(xrayRaw, `"echServerKeys": "`+in.Security.ECHServerKeys+`"`) || !strings.Contains(xrayRaw, `"minVersion": "1.3"`) {
		t.Fatalf("xray ECH render missing expected fields:\n%s", xrayRaw)
	}

	// sing-box server render
	sbRendered, err := Render(TypeSingbox, []Inbound{in})
	if err != nil {
		t.Fatalf("Render(singbox): %v", err)
	}
	sbRaw := sbRendered.Files[0].Content
	if !strings.Contains(sbRaw, "BEGIN ECH KEYS") || !strings.Contains(sbRaw, `"min_version": "1.3"`) {
		t.Fatalf("singbox ECH render missing expected fields:\n%s", sbRaw)
	}

	ep := Endpoint{Name: "ECH-Node", Host: "203.0.113.10", Port: 443, Inbound: in}

	// ShareURI
	uri, ok := ShareURI(ep)
	if !ok {
		t.Fatal("ShareURI returned false")
	}
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", uri, err)
	}
	if got := u.Query().Get("ech"); got != in.Security.ECHConfigList {
		t.Fatalf("ShareURI ech=%q, want %q", got, in.Security.ECHConfigList)
	}

	// Clash / Mihomo, Stash, Shadowrocket
	clash, _, err := Subscription(FormatClash, []Endpoint{ep}, SubOptions{})
	if err != nil {
		t.Fatalf("Subscription(clash): %v", err)
	}
	if !strings.Contains(clash, "ech-opts:") || !strings.Contains(clash, "enable: true") || !strings.Contains(clash, in.Security.ECHConfigList) {
		t.Fatalf("Mihomo export missing ech-opts:\n%s", clash)
	}
	for _, format := range []string{FormatStash, FormatShadowrocket} {
		out, _, err := Subscription(format, []Endpoint{ep}, SubOptions{})
		if err != nil {
			t.Fatalf("Subscription(%s): %v", format, err)
		}
		if strings.Contains(out, "ech-opts:") {
			t.Fatalf("%s must strip ech-opts:\n%s", format, out)
		}
	}

	// sing-box outbound export + imported Mihomo proxy round-trip
	sbSub, _, err := Subscription(FormatSingbox, []Endpoint{ep}, SubOptions{})
	if err != nil {
		t.Fatalf("Subscription(singbox): %v", err)
	}
	if !strings.Contains(sbSub, "BEGIN ECH CONFIGS") {
		t.Fatalf("sing-box client outbound missing BEGIN ECH CONFIGS:\n%s", sbSub)
	}
	imported, parseErrs := ParseImport(clash)
	if len(parseErrs) > 0 || len(imported) == 0 {
		t.Fatalf("ParseImport(clash): len=%d errs=%v", len(imported), parseErrs)
	}
	sbImported, ok := SingboxOutbounds(Endpoint{Name: "imp", Host: "203.0.113.10", Port: 443, Proxy: imported[0].Proxy})
	if !ok || len(sbImported) == 0 {
		t.Fatal("SingboxOutbounds(imported) failed")
	}
	impJSON, _ := json.Marshal(sbImported[0])
	if !strings.Contains(string(impJSON), "BEGIN ECH CONFIGS") {
		t.Fatalf("imported Clash ech-opts not carried to sing-box outbound: %s", string(impJSON))
	}

	// Chained outbound to ECH target (Xray)
	front := Inbound{
		ID:       20,
		Protocol: ProtocolShadowsocks,
		Port:     10000,
		Settings: Settings{Method: DefaultSSMethod, Password: ShadowsocksPassword(DefaultSSMethod)},
		Via:      &ep,
	}
	xrayChainRendered, err := Render(TypeXray, []Inbound{front})
	if err != nil {
		t.Fatalf("Render(xray chain): %v", err)
	}
	xrayChainRaw := xrayChainRendered.Files[0].Content
	if !strings.Contains(xrayChainRaw, `"echConfigList": "`+in.Security.ECHConfigList+`"`) {
		t.Fatalf("xray chain outbound missing echConfigList:\n%s", xrayChainRaw)
	}

	// Regenerate rotates ECH keys while keeping ECH enabled & public name.
	oldKeys := in.Security.ECHServerKeys
	if err := Regenerate(TypeXray, &in); err != nil {
		t.Fatalf("Regenerate: %v", err)
	}
	if !in.Security.ECHEnabled || in.Security.ECHPublicName != "public-front.example.com" || in.Security.ECHServerKeys == "" || in.Security.ECHServerKeys == oldKeys {
		t.Fatalf("Regenerate did not cleanly rotate ECH keys: %+v", in.Security)
	}
}

func TestCDNECHNormalizationAndExport(t *testing.T) {
	origin := Inbound{
		ID:       30,
		Protocol: ProtocolVLESS,
		Port:     443,
		Settings: Settings{UUID: testUUID},
		Transport: Transport{
			Type: TransportWS,
			Path: "/ws",
		},
		Security: Security{
			Type:          SecurityTLS,
			SNI:           "origin.example.com",
			CertMode:      CertModeSelf,
			ECHEnabled:    true,
			ECHPublicName: "origin-public.example.com",
		},
	}
	if err := Normalize(TypeXray, &origin); err != nil {
		t.Fatalf("Normalize: %v", err)
	}

	// Edge TLS disabled + ECH enabled must be rejected.
	off := false
	badCDN := CDNConfig{Enabled: true, Domain: "cdn.example.com", EdgePort: 80, EdgeTLS: &off, ECHEnabled: true}
	if err := NormalizeCDNConfig(origin, &badCDN); err == nil {
		t.Fatal("expected error when CDN edge TLS is off with ECH enabled")
	}

	cfg := CDNConfig{
		Enabled:       true,
		Domain:        "cdn.example.com",
		EdgePort:      443,
		ECHEnabled:    true,
		ECHQuerySNI:   "cloudflare-ech.com",
		ECHConfigList: "https://dns.alidns.com/dns-query",
	}
	if err := NormalizeCDNConfig(origin, &cfg); err != nil {
		t.Fatalf("NormalizeCDNConfig: %v", err)
	}

	ep := ApplyCDNToEndpoint(Endpoint{Name: "CDN", Host: "203.0.113.10", Port: 443, Inbound: origin}, cfg, "104.16.132.229", 443, "CF-ECH")
	if ep.Inbound.Security.ECHEnabled || ep.Inbound.Security.ECHServerKeys != "" {
		t.Fatal("ApplyCDNToEndpoint leaked origin ECH settings into CDN endpoint")
	}
	if ep.CDNECH == nil || !ep.CDNECH.Enabled {
		t.Fatal("expected CDNECH attached to CDN endpoint")
	}

	clash, _, err := Subscription(FormatClash, []Endpoint{ep}, SubOptions{})
	if err != nil {
		t.Fatalf("Subscription(clash): %v", err)
	}
	if !strings.Contains(clash, "ech-opts:") || !strings.Contains(clash, `query-server-name: "cloudflare-ech.com"`) || strings.Contains(clash, origin.Security.ECHConfigList) {
		t.Fatalf("CDN Mihomo output unexpected:\n%s", clash)
	}

	uri, ok := ShareURI(ep)
	if !ok {
		t.Fatal("ShareURI(CDN) returned false")
	}
	u, _ := url.Parse(uri)
	if got := u.Query().Get("ech"); got != "cloudflare-ech.com+https://dns.alidns.com/dns-query" {
		t.Fatalf("CDN ShareURI ech=%q, want cloudflare-ech.com+https://dns.alidns.com/dns-query", got)
	}
}
