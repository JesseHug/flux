package kernel

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	tsubasaMaxRatePattern = regexp.MustCompile(`^\d+(\.\d+)?[KkMmGg]?$`)
	tsubasaExtraKeyPat    = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// tsubasaReservedKeys are managed by FLUX directly and rejected in TsubasaExtra.
var tsubasaReservedKeys = map[string]bool{
	"mode":     true,
	"listen":   true,
	"tun":      true,
	"tun-addr": true,
	"peers":    true,
	"password": true,
	"control":  true,
	"firewall": true,
	"mesh":     true,
}

func normalizeTsubasa(s *Settings) error {
	if s.Password == "" {
		s.Password = RandomPassword()
	}
	if len(s.Password) < 8 || len(s.Password) > 128 || strings.ContainsAny(s.Password, " \t\r\n\"'") {
		return errors.New("Tsubasa 密码长度需在 8-128 之间，且不能包含空白或引号")
	}
	for _, r := range s.Password {
		if r < 0x20 || r == 0x7f {
			return errors.New("Tsubasa 密码不能包含控制字符")
		}
	}

	s.TsubasaTunAddr = strings.TrimSpace(s.TsubasaTunAddr)
	if s.TsubasaTunAddr == "" {
		s.TsubasaTunAddr = DefaultTsubasaTunAddr
	}
	v4, v6, err := ParseTsubasaTunAddr(s.TsubasaTunAddr)
	if err != nil {
		return err
	}
	if v6.IsValid() {
		s.TsubasaTunAddr = v4.String() + "," + v6.String()
	} else {
		s.TsubasaTunAddr = v4.String()
	}

	s.TsubasaLook = strings.ToLower(strings.TrimSpace(s.TsubasaLook))
	switch s.TsubasaLook {
	case "", "quic":
	default:
		return fmt.Errorf("不支持的 Tsubasa 伪装模式 %s（仅支持留空或 quic）", s.TsubasaLook)
	}

	s.TsubasaLookSite = strings.TrimSpace(s.TsubasaLookSite)
	if s.TsubasaLookSite != "" {
		host, portStr, err := net.SplitHostPort(s.TsubasaLookSite)
		if err != nil || host == "" {
			return errors.New("Tsubasa 伪装回落站点格式应为 host:port，例如 www.example.org:443")
		}
		if p, err := strconv.Atoi(portStr); err != nil || p < 1 || p > 65535 {
			return errors.New("Tsubasa 伪装回落站点端口无效")
		}
	}

	s.TsubasaSNI = strings.TrimSpace(s.TsubasaSNI)
	if s.TsubasaSNI != "" {
		if net.ParseIP(s.TsubasaSNI) != nil || !hostPattern.MatchString(s.TsubasaSNI) {
			return errors.New("Tsubasa SNI 必须是合法域名")
		}
	}

	s.TsubasaMaxRate = strings.TrimSpace(s.TsubasaMaxRate)
	if s.TsubasaMaxRate != "" && !tsubasaMaxRatePattern.MatchString(s.TsubasaMaxRate) {
		return errors.New("Tsubasa 最大速率格式应如 100M、500K 或 1G")
	}

	s.TsubasaAlso = strings.TrimSpace(s.TsubasaAlso)
	if s.TsubasaAlso != "" {
		var parts []string
		for _, raw := range strings.Split(s.TsubasaAlso, ",") {
			item := strings.TrimSpace(raw)
			if item == "" {
				continue
			}
			if a, err := netip.ParseAddr(item); err == nil {
				parts = append(parts, a.Unmap().String())
				continue
			}
			if ap, err := netip.ParseAddrPort(item); err == nil && ap.Port() != 0 {
				parts = append(parts, netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()).String())
				continue
			}
			return fmt.Errorf("Tsubasa 额外入口 %q 格式应为 IP 或 IP:端口（逗号分隔）", item)
		}
		s.TsubasaAlso = strings.Join(parts, ",")
	}

	s.TsubasaExtra = strings.TrimSpace(s.TsubasaExtra)
	if s.TsubasaExtra != "" {
		cleaned, err := validateTsubasaExtra(s.TsubasaExtra)
		if err != nil {
			return err
		}
		s.TsubasaExtra = cleaned
	}
	return nil
}

// ParseTsubasaTunAddr parses "10.9.0.1/24" or "10.9.0.1/24,fd09::1/64".
// An IPv4 prefix is required (yamabiko requires IPv4 in the tunnel).
func ParseTsubasaTunAddr(raw string) (v4 netip.Prefix, v6 netip.Prefix, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = DefaultTsubasaTunAddr
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 2 {
		return v4, v6, errors.New("Tsubasa 隧道网段最多包含一个 IPv4 和一个 IPv6 CIDR")
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			return v4, v6, errors.New("Tsubasa 隧道网段格式错误")
		}
		pfx, perr := netip.ParsePrefix(p)
		if perr != nil {
			return v4, v6, fmt.Errorf("Tsubasa 隧道网段 %q 不是合法 CIDR", p)
		}
		if pfx.Addr().Is4() {
			if v4.IsValid() {
				return v4, v6, errors.New("Tsubasa 隧道网段不能重复指定 IPv4")
			}
			if pfx.Bits() > 29 {
				return v4, v6, errors.New("Tsubasa IPv4 隧道网段掩码不能大于 /29（至少需要多个客户地址）")
			}
			v4 = pfx
		} else {
			if v6.IsValid() {
				return v4, v6, errors.New("Tsubasa 隧道网段不能重复指定 IPv6")
			}
			if pfx.Bits() > 120 {
				return v4, v6, errors.New("Tsubasa IPv6 隧道网段掩码不能大于 /120")
			}
			v6 = pfx
		}
	}
	if !v4.IsValid() {
		return v4, v6, errors.New("Tsubasa 隧道网段必须包含 IPv4 CIDR，例如 10.9.0.1/24")
	}
	return v4, v6, nil
}

// TsubasaUserPassword returns the per-user password placed in peers.toml and
// the user's tsubasa:// link, guaranteeing it never collides with [default].
func TsubasaUserPassword(in Inbound, u User) string {
	pw := u.Password
	if pw == "" {
		pw = fmt.Sprintf("%s-u%d", in.Settings.Password, u.ID)
	} else if pw == in.Settings.Password {
		pw = fmt.Sprintf("%s-u%d", pw, u.ID)
	}
	return pw
}

// TsubasaClientIPs deterministically derives the client's tunnel IP(s) and
// CIDR string (for yamabiko's ip= parameter) from the server tun-addr.
// userID == 0 selects the owner ([default]) address (.2).
// Subscription users map deterministically into .3 .. .254.
func TsubasaClientIPs(tunAddr string, userID int64) (plainIPs []string, cidrs string, err error) {
	v4, v6, err := ParseTsubasaTunAddr(tunAddr)
	if err != nil {
		return nil, "", err
	}
	hostOctet := byte(2)
	if userID > 0 {
		hostOctet = byte((userID-1)%252) + 3
	}
	return tsubasaIPsForHost(v4, v6, hostOctet)
}

func tsubasaIPsForHost(v4, v6 netip.Prefix, hostOctet byte) (plainIPs []string, cidrs string, err error) {
	base4 := v4.Masked().Addr().As4()
	if v4.Bits() <= 24 {
		base4[3] = hostOctet
	} else {
		// Smaller subnets (/25../29): keep within usable range after .1.
		server4 := v4.Addr().As4()
		base4 = server4
		candidate := int(hostOctet) - 1 // .2 -> +1, .3 -> +2
		size := 1 << uint(32-v4.Bits())
		maxHost := size - 2
		if maxHost < 2 {
			return nil, "", errors.New("Tsubasa IPv4 子网地址不足")
		}
		offset := (candidate-1)%(maxHost-1) + 2
		addr := v4.Masked().Addr().As4()
		addr[3] += byte(offset)
		base4 = addr
	}
	ip4 := netip.AddrFrom4(base4)
	if ip4 == v4.Addr() {
		return nil, "", errors.New("Tsubasa 客户端地址与服务端地址冲突")
	}
	plainIPs = []string{ip4.String()}
	cidrParts := []string{netip.PrefixFrom(ip4, v4.Bits()).String()}
	if v6.IsValid() {
		b6 := v6.Masked().Addr().As16()
		b6[15] = hostOctet
		ip6 := netip.AddrFrom16(b6)
		if ip6 == v6.Addr() {
			b6[15] = hostOctet + 1
			ip6 = netip.AddrFrom16(b6)
		}
		plainIPs = append(plainIPs, ip6.String())
		cidrParts = append(cidrParts, netip.PrefixFrom(ip6, v6.Bits()).String())
	}
	return plainIPs, strings.Join(cidrParts, ","), nil
}

// TsubasaSubnetsOverlap reports whether two tun-addr strings share an IPv4 or
// IPv6 subnet.
func TsubasaSubnetsOverlap(a, b string) bool {
	a4, a6, errA := ParseTsubasaTunAddr(a)
	b4, b6, errB := ParseTsubasaTunAddr(b)
	if errA != nil || errB != nil {
		return false
	}
	if a4.Overlaps(b4) {
		return true
	}
	if a6.IsValid() && b6.IsValid() && a6.Overlaps(b6) {
		return true
	}
	return false
}

// NextTsubasaTunAddr picks the lowest unused 10.9.<N>.1/24 among existing
// tun-addr strings on a node.
func NextTsubasaTunAddr(existing []string) string {
	for n := 0; n <= 255; n++ {
		candidate := fmt.Sprintf("10.9.%d.1/24", n)
		clash := false
		for _, ex := range existing {
			if strings.TrimSpace(ex) != "" && TsubasaSubnetsOverlap(candidate, ex) {
				clash = true
				break
			}
		}
		if !clash {
			return candidate
		}
	}
	return DefaultTsubasaTunAddr
}

func validateTsubasaExtra(raw string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			return "", fmt.Errorf("Tsubasa 高级配置第 %d 行缺少 '='", i+1)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if !tsubasaExtraKeyPat.MatchString(key) {
			return "", fmt.Errorf("Tsubasa 高级配置键名 %q 无效", key)
		}
		if tsubasaReservedKeys[key] {
			return "", fmt.Errorf("Tsubasa 高级配置不能覆盖受管字段 %q", key)
		}
		if val == "" || strings.ContainsAny(val, "\x00") {
			return "", fmt.Errorf("Tsubasa 高级配置 %q 值为空或非法", key)
		}
		out = append(out, key+" = "+val)
	}
	return strings.Join(out, "\n"), nil
}

// tsubasaIfName returns a valid Linux interface name (<= 15 bytes).
func tsubasaIfName(inboundID int64) string {
	name := fmt.Sprintf("tsub%d", inboundID)
	if len(name) > 15 {
		return name[:15]
	}
	return name
}

// renderTsubasa runs one tsubasa-tun process per inbound, with an isolated
// exit config, peers.toml (hot-reloaded via Unix socket /v1/reload), and TUN
// device. firewall = false prevents tsubasa-tun from hijacking free UDP ports
// or colliding with FLUX nftables while gateway = true still sets up NAT.
func renderTsubasa(inbounds []Inbound) (Rendered, error) {
	var out Rendered
	for _, in := range inbounds {
		if in.Protocol != ProtocolTsubasa {
			return Rendered{}, fmt.Errorf("Tsubasa 内核不支持协议 %s", in.Protocol)
		}
		if in.Via != nil {
			return Rendered{}, errors.New("Tsubasa 内核不支持链式出站")
		}
		if len(in.Split) > 0 {
			return Rendered{}, errors.New("Tsubasa 内核不支持分流")
		}
		if len(in.Users) > TsubasaMaxPeers-1 {
			return Rendered{}, fmt.Errorf("Tsubasa 单个入站最多支持 %d 个订阅用户（含默认账号共 %d 个）", TsubasaMaxPeers-1, TsubasaMaxPeers)
		}

		v4, v6, err := ParseTsubasaTunAddr(in.Settings.TsubasaTunAddr)
		if err != nil {
			return Rendered{}, err
		}
		tunAddr := v4.String()
		if v6.IsValid() {
			tunAddr += "," + v6.String()
		}
		listenHost := in.Listen
		if listenHost == "::" || listenHost == "0.0.0.0" {
			listenHost = ""
		}
		listen := net.JoinHostPort(listenHost, strconv.Itoa(in.Port))
		if listenHost == "" {
			listen = ":" + strconv.Itoa(in.Port)
		}

		var exit strings.Builder
		exit.WriteString(`mode = "server"` + "\n")
		fmt.Fprintf(&exit, "listen = %s\n", strconv.Quote(listen))
		fmt.Fprintf(&exit, "tun = %s\n", strconv.Quote(tsubasaIfName(in.ID)))
		fmt.Fprintf(&exit, "tun-addr = %s\n", strconv.Quote(tunAddr))
		exit.WriteString("gateway = true\n")
		exit.WriteString("streams = true\n")
		exit.WriteString("fec = true\n")
		exit.WriteString("multi = true\n")
		exit.WriteString("firewall = false\n")
		if in.Transport.Type == TransportAuto {
			exit.WriteString(`transport = "auto"` + "\n")
		}
		if in.Settings.TsubasaLook != "" {
			fmt.Fprintf(&exit, "look = %s\n", strconv.Quote(in.Settings.TsubasaLook))
		}
		if in.Settings.TsubasaLookSite != "" {
			fmt.Fprintf(&exit, "look-site = %s\n", strconv.Quote(in.Settings.TsubasaLookSite))
		}
		if in.Settings.TsubasaMaxRate != "" {
			fmt.Fprintf(&exit, "max-rate = %s\n", strconv.Quote(in.Settings.TsubasaMaxRate))
		}
		if in.Settings.TsubasaExtra != "" {
			extra, err := validateTsubasaExtra(in.Settings.TsubasaExtra)
			if err != nil {
				return Rendered{}, err
			}
			if extra != "" {
				exit.WriteString(extra + "\n")
			}
		}

		// Render peers.toml with [default] plus sorted [u<ID>] sections.
		var peers strings.Builder
		ownerIPs, _, err := tsubasaIPsForHost(v4, v6, 2)
		if err != nil {
			return Rendered{}, err
		}
		writePeerSection(&peers, "default", in.Settings.Password, ownerIPs)

		sortedUsers := make([]User, len(in.Users))
		copy(sortedUsers, in.Users)
		sort.Slice(sortedUsers, func(i, j int) bool { return sortedUsers[i].ID < sortedUsers[j].ID })

		usedOctets := map[byte]bool{2: true}
		if v4.Addr().As4()[3] != 0 {
			usedOctets[v4.Addr().As4()[3]] = true
		}
		for _, u := range sortedUsers {
			octet := byte((u.ID-1)%252) + 3
			for attempts := 0; usedOctets[octet] && attempts < 252; attempts++ {
				if octet >= 254 {
					octet = 3
				} else {
					octet++
				}
			}
			if usedOctets[octet] {
				return Rendered{}, errors.New("Tsubasa 隧道地址池已满")
			}
			usedOctets[octet] = true
			ips, _, err := tsubasaIPsForHost(v4, v6, octet)
			if err != nil {
				return Rendered{}, err
			}
			writePeerSection(&peers, u.Name(), TsubasaUserPassword(in, u), ips)
		}

		name := fmt.Sprintf("tsubasa-%d", in.ID)
		exitFile := name + ".toml"
		peersFile := name + "-peers.toml"
		out.Files = append(out.Files,
			File{Name: exitFile, Content: exit.String()},
			File{Name: peersFile, Content: peers.String()},
		)
		out.Processes = append(out.Processes, Process{
			Name: name,
			Args: []string{
				"-config", "{RUN_DIR}/" + exitFile,
				"-peers", "{RUN_DIR}/" + peersFile,
				"-control", "unix:{RUN_DIR}/" + name + ".sock",
			},
		})
	}
	out.Idle = len(out.Processes) == 0
	return out, nil
}

func writePeerSection(b *strings.Builder, name, password string, ips []string) {
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(b, "[%s]\n", name)
	fmt.Fprintf(b, "password = %s\n", strconv.Quote(password))
	quoted := make([]string, len(ips))
	for i, ip := range ips {
		quoted[i] = strconv.Quote(ip)
	}
	fmt.Fprintf(b, "ips = [%s]\n", strings.Join(quoted, ", "))
}

// tsubasaClientSNI resolves the SNI sent by yamabiko / Mihomo clients.
func tsubasaClientSNI(s Settings) string {
	if s.TsubasaSNI != "" {
		return s.TsubasaSNI
	}
	if s.TsubasaLookSite != "" {
		if siteHost, _, err := net.SplitHostPort(s.TsubasaLookSite); err == nil && strings.Contains(siteHost, ".") && net.ParseIP(siteHost) == nil {
			return siteHost
		}
	}
	return ""
}

// buildTsubasaURI renders the exact tsubasa:// share link understood by yamabiko.
func buildTsubasaURI(e Endpoint) string {
	in := e.Inbound
	s := in.Settings
	u := url.URL{
		Scheme:   "tsubasa",
		Host:     hostPort(e.Host, e.Port),
		Fragment: e.Name,
	}
	if s.Password != "" {
		u.User = url.User(s.Password)
	}
	q := url.Values{}
	if in.Transport.Type == TransportAuto {
		q.Set("transport", "faketcp-auto")
	}
	if s.TsubasaLook != "" {
		q.Set("look", s.TsubasaLook)
		q.Set("hello", "browser")
		if sni := tsubasaClientSNI(s); sni != "" {
			q.Set("sni", sni)
		}
	} else {
		q.Set("obfs", "tls")
	}
	ip := in.tsubasaClientIP
	if ip == "" {
		if _, cidrs, err := TsubasaClientIPs(s.TsubasaTunAddr, 0); err == nil {
			ip = cidrs
		}
	}
	if ip != "" {
		q.Set("ip", ip)
	}
	if s.TsubasaAlso != "" {
		q.Set("also", s.TsubasaAlso)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
