package kernel

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	DefaultECHPublicName = "cloudflare-ech.com"
	DefaultECHDoH        = "https://dns.alidns.com/dns-query"

	echVersionDraft = uint16(0xfe0d)
	echKEMX25519    = uint16(0x0020)

	echPEMTypeKeys    = "ECH KEYS"
	echPEMTypeConfigs = "ECH CONFIGS"
)

var echCipherSuites = [][2]uint16{
	{0x0001, 0x0001}, // HKDF-SHA256 / AES-128-GCM
	{0x0001, 0x0002}, // HKDF-SHA256 / AES-256-GCM
	{0x0001, 0x0003}, // HKDF-SHA256 / ChaCha20Poly1305
	{0x0002, 0x0001}, // HKDF-SHA384 / AES-128-GCM
	{0x0002, 0x0002}, // HKDF-SHA384 / AES-256-GCM
	{0x0002, 0x0003}, // HKDF-SHA384 / ChaCha20Poly1305
	{0x0003, 0x0001}, // HKDF-SHA512 / AES-128-GCM
	{0x0003, 0x0002}, // HKDF-SHA512 / AES-256-GCM
	{0x0003, 0x0003}, // HKDF-SHA512 / ChaCha20Poly1305
}

func normalizeECHPublicName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if name == "" || len(name) > 255 || net.ParseIP(name) != nil || !hostPattern.MatchString(name) {
		return "", errors.New("ECH 公开域名格式错误")
	}
	return name, nil
}

// GenerateECHKeySet creates an X25519 ECH server key set and matching client
// ECHConfigList (both standard Base64 encoded) for publicName.
func GenerateECHKeySet(publicName string) (serverKeysB64, configListB64 string, err error) {
	name, err := normalizeECHPublicName(publicName)
	if err != nil {
		return "", "", err
	}
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("生成 ECH 密钥失败: %w", err)
	}
	configID := randomBytes(1)[0]
	pubBytes := priv.PublicKey().Bytes()
	privBytes := priv.Bytes()

	// Build ECHConfigContent (RFC 9849 / draft-ietf-tls-esni).
	var content []byte
	content = append(content, configID)
	content = binary.BigEndian.AppendUint16(content, echKEMX25519)
	content = binary.BigEndian.AppendUint16(content, uint16(len(pubBytes)))
	content = append(content, pubBytes...)
	content = binary.BigEndian.AppendUint16(content, uint16(len(echCipherSuites)*4))
	for _, suite := range echCipherSuites {
		content = binary.BigEndian.AppendUint16(content, suite[0])
		content = binary.BigEndian.AppendUint16(content, suite[1])
	}
	content = append(content, 0) // maximum_name_length
	content = append(content, byte(len(name)))
	content = append(content, name...)
	content = binary.BigEndian.AppendUint16(content, 0) // extensions length

	// Single ECHConfig = version(2) + length(2) + content.
	config := make([]byte, 0, 4+len(content))
	config = binary.BigEndian.AppendUint16(config, echVersionDraft)
	config = binary.BigEndian.AppendUint16(config, uint16(len(content)))
	config = append(config, content...)

	// ECHConfigList = totalLength(2) + config.
	configList := make([]byte, 0, 2+len(config))
	configList = binary.BigEndian.AppendUint16(configList, uint16(len(config)))
	configList = append(configList, config...)

	// Server key entry = privLen(2) + priv + configLen(2) + config.
	keySet := make([]byte, 0, 4+len(privBytes)+len(config))
	keySet = binary.BigEndian.AppendUint16(keySet, uint16(len(privBytes)))
	keySet = append(keySet, privBytes...)
	keySet = binary.BigEndian.AppendUint16(keySet, uint16(len(config)))
	keySet = append(keySet, config...)

	return base64.StdEncoding.EncodeToString(keySet), base64.StdEncoding.EncodeToString(configList), nil
}

func decodeECHPayload(raw, wantPEMType string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("ECH 数据不能为空")
	}
	if strings.Contains(trimmed, "-----BEGIN ") {
		rest := []byte(trimmed)
		for len(rest) > 0 {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			if wantPEMType == "" || block.Type == wantPEMType {
				if len(block.Bytes) == 0 {
					return nil, errors.New("ECH PEM 内容为空")
				}
				return block.Bytes, nil
			}
		}
		return nil, fmt.Errorf("未找到有效的 %s PEM 块", wantPEMType)
	}
	compact := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		default:
			return r
		}
	}, trimmed)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(compact); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	return nil, errors.New("ECH Base64 编码格式错误")
}

// validateECHConfig parses one ECHConfig at the front of buf, returning its
// full encoded byte slice, its public_name, and the remaining bytes.
func parseSingleECHConfig(buf []byte) (config []byte, publicName string, rest []byte, err error) {
	if len(buf) < 4 {
		return nil, "", nil, errors.New("ECH 配置长度不足")
	}
	version := binary.BigEndian.Uint16(buf[0:2])
	bodyLen := int(binary.BigEndian.Uint16(buf[2:4]))
	if version != echVersionDraft {
		return nil, "", nil, fmt.Errorf("不支持的 ECH 版本 0x%04x", version)
	}
	if bodyLen <= 0 || 4+bodyLen > len(buf) {
		return nil, "", nil, errors.New("ECH 配置长度无效")
	}
	config = buf[:4+bodyLen]
	rest = buf[4+bodyLen:]
	body := buf[4 : 4+bodyLen]

	// content: config_id(1) + kem_id(2) + pub_len(2) + pub + suites_len(2) + suites + max_name_len(1) + name_len(1) + name + ext_len(2) + ext
	pos := 1 + 2
	if pos+2 > len(body) {
		return nil, "", nil, errors.New("ECH 配置缺少公钥")
	}
	pubLen := int(binary.BigEndian.Uint16(body[pos : pos+2]))
	pos += 2
	if pubLen <= 0 || pos+pubLen+2 > len(body) {
		return nil, "", nil, errors.New("ECH 公钥长度无效")
	}
	pos += pubLen
	suitesLen := int(binary.BigEndian.Uint16(body[pos : pos+2]))
	pos += 2
	if suitesLen == 0 || suitesLen%4 != 0 || pos+suitesLen+2 > len(body) {
		return nil, "", nil, errors.New("ECH 密码套件长度无效")
	}
	pos += suitesLen
	pos++ // maximum_name_length
	nameLen := int(body[pos])
	pos++
	if nameLen <= 0 || pos+nameLen+2 > len(body) {
		return nil, "", nil, errors.New("ECH 公开域名长度无效")
	}
	publicName = string(body[pos : pos+nameLen])
	pos += nameLen
	extLen := int(binary.BigEndian.Uint16(body[pos : pos+2]))
	pos += 2
	if pos+extLen != len(body) {
		return nil, "", nil, errors.New("ECH 扩展长度不匹配")
	}
	return config, publicName, rest, nil
}

// ParseECHServerKeys validates an ECH server key set (either Xray Base64
// ECHServerKeys or PEM "BEGIN ECH KEYS") and returns canonical Base64 strings,
// the first config's public name, and Go stdlib TLS key structs.
func ParseECHServerKeys(raw string) (serverKeysB64, configListB64, publicName string, keys []tls.EncryptedClientHelloKey, err error) {
	b, err := decodeECHPayload(raw, echPEMTypeKeys)
	if err != nil {
		return "", "", "", nil, err
	}
	pos := 0
	var allConfigs []byte
	for pos < len(b) {
		if pos+2 > len(b) {
			return "", "", "", nil, errors.New("ECH 服务端私钥格式错误")
		}
		privLen := int(binary.BigEndian.Uint16(b[pos : pos+2]))
		pos += 2
		if privLen <= 0 || pos+privLen+2 > len(b) {
			return "", "", "", nil, errors.New("ECH 服务端私钥长度无效")
		}
		priv := append([]byte(nil), b[pos:pos+privLen]...)
		pos += privLen

		cfgLen := int(binary.BigEndian.Uint16(b[pos : pos+2]))
		pos += 2
		if cfgLen <= 0 || pos+cfgLen > len(b) {
			return "", "", "", nil, errors.New("ECH 配置块长度无效")
		}
		cfgSlice := append([]byte(nil), b[pos:pos+cfgLen]...)
		pos += cfgLen

		parsedCfg, pub, rem, err := parseSingleECHConfig(cfgSlice)
		if err != nil || len(rem) != 0 {
			if err != nil {
				return "", "", "", nil, err
			}
			return "", "", "", nil, errors.New("ECH 服务端配置包含多余字节")
		}
		if publicName == "" {
			publicName = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(pub), "."))
		}
		allConfigs = append(allConfigs, parsedCfg...)
		keys = append(keys, tls.EncryptedClientHelloKey{
			Config:      parsedCfg,
			PrivateKey:  priv,
			SendAsRetry: true,
		})
	}
	if len(keys) == 0 {
		return "", "", "", nil, errors.New("ECH 服务端密钥不能为空")
	}
	configList := make([]byte, 0, 2+len(allConfigs))
	configList = binary.BigEndian.AppendUint16(configList, uint16(len(allConfigs)))
	configList = append(configList, allConfigs...)

	return base64.StdEncoding.EncodeToString(b), base64.StdEncoding.EncodeToString(configList), publicName, keys, nil
}

// ParseECHConfigList validates an ECHConfigList (Base64 or PEM "BEGIN ECH CONFIGS")
// and returns canonical Base64 and the first config's public name.
func ParseECHConfigList(raw string) (configListB64, publicName string, err error) {
	b, err := decodeECHPayload(raw, echPEMTypeConfigs)
	if err != nil {
		return "", "", err
	}
	if len(b) < 6 {
		return "", "", errors.New("ECHConfigList 长度过短")
	}
	listLen := int(binary.BigEndian.Uint16(b[0:2]))
	if listLen <= 0 || 2+listLen != len(b) {
		return "", "", errors.New("ECHConfigList 外层长度不匹配")
	}
	rem := b[2:]
	count := 0
	for len(rem) > 0 {
		_, pub, next, err := parseSingleECHConfig(rem)
		if err != nil {
			return "", "", err
		}
		if publicName == "" {
			publicName = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(pub), "."))
		}
		count++
		rem = next
	}
	if count == 0 {
		return "", "", errors.New("ECHConfigList 不包含有效配置")
	}
	return base64.StdEncoding.EncodeToString(b), publicName, nil
}

// ECHServerKeysPEM encodes canonical Base64 ECHServerKeys as a PEM block for sing-box.
func ECHServerKeysPEM(serverKeysB64 string) string {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(serverKeysB64))
	if err != nil || len(b) == 0 {
		return ""
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: echPEMTypeKeys, Bytes: b}))
}

// ECHConfigListPEM encodes canonical Base64 ECHConfigList as a PEM block for sing-box clients.
func ECHConfigListPEM(configListB64 string) string {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(configListB64))
	if err != nil || len(b) == 0 {
		return ""
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: echPEMTypeConfigs, Bytes: b}))
}

// NormalizeECHDoHOrConfig validates a CDN client's ECH input, accepting empty
// (dynamic DNS HTTPS lookup), a DoH/UDP resolver spec (e.g.
// "https://dns.alidns.com/dns-query" or "domain+https://..."), or a static
// Base64 / PEM ECHConfigList.
func NormalizeECHDoHOrConfig(raw string) (configListB64, dohSpec string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", nil
	}
	if strings.Contains(trimmed, "://") {
		if strings.ContainsAny(trimmed, " \t\r\n") {
			return "", "", errors.New("ECH DoH 地址不能包含空白字符")
		}
		rawURL := trimmed
		if idx := strings.Index(trimmed, "+"); idx >= 0 {
			domain := strings.TrimSpace(trimmed[:idx])
			if domain == "" || !hostPattern.MatchString(domain) {
				return "", "", errors.New("ECH DoH 查询域名格式错误")
			}
			rawURL = trimmed[idx+1:]
		}
		u, parseErr := url.Parse(rawURL)
		if parseErr != nil || (u.Scheme != "https" && u.Scheme != "udp") || strings.TrimSpace(u.Host) == "" {
			return "", "", errors.New("ECH DoH 地址需以 https:// 或 udp:// 开头")
		}
		return "", trimmed, nil
	}
	cfg, _, err := ParseECHConfigList(trimmed)
	if err != nil {
		return "", "", err
	}
	return cfg, "", nil
}
