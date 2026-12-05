package handler

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"

	"filippo.io/age"
	"filippo.io/age/armor"

	"go-backend/internal/http/response"
)

const (
	backupEncryptNone          = "none"
	backupEncryptAgePubkey     = "age_pubkey"
	backupEncryptAgePassphrase = "age_passphrase"

	ageBinaryHeader = "age-encryption.org/v1"
)

// ageScryptWorkFactor is the standard age scrypt work factor (2^18); tests may
// temporarily lower it for fast execution.
var ageScryptWorkFactor = 18

func normalizeBackupEncryptMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "", backupEncryptNone:
		return backupEncryptNone, nil
	case backupEncryptAgePubkey, backupEncryptAgePassphrase:
		return mode, nil
	default:
		return "", errText("不支持的加密方式，请选择不加密、age 公钥或 age 口令")
	}
}

func parseAgeRecipients(raw string) ([]age.Recipient, []string, error) {
	seen := make(map[string]bool)
	var recipients []age.Recipient
	var normalized []string
	hasPQ := false
	hasClassic := false
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		for _, tok := range strings.FieldsFunc(line, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t'
		}) {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			var rec age.Recipient
			var canon string
			if pqRec, err := age.ParseHybridRecipient(tok); err == nil {
				rec = pqRec
				canon = pqRec.String()
				hasPQ = true
			} else if classicRec, err := age.ParseX25519Recipient(tok); err == nil {
				rec = classicRec
				canon = classicRec.String()
				hasClassic = true
			} else {
				return nil, nil, errText("age 公钥格式无效，请填写后量子公钥（age1pq1...）或经典公钥（age1...）")
			}
			if seen[canon] {
				continue
			}
			seen[canon] = true
			recipients = append(recipients, rec)
			normalized = append(normalized, canon)
		}
	}
	if hasPQ && hasClassic {
		return nil, nil, errText("后量子混合公钥（age1pq1...）与经典 X25519 公钥（age1...）不能混用于同一次加密")
	}
	return recipients, normalized, nil
}

func ageEncryptRecipients(plain []byte, recipients []age.Recipient) ([]byte, error) {
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recipients...)
	if err != nil {
		return nil, fmt.Errorf("age 加密初始化失败：%v", err)
	}
	if _, err := w.Write(plain); err != nil {
		return nil, fmt.Errorf("age 加密写入失败：%v", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("age 加密完成失败：%v", err)
	}
	return buf.Bytes(), nil
}

func ageEncryptPassphrase(plain []byte, passphrase string) ([]byte, error) {
	r, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, fmt.Errorf("age 口令无效：%v", err)
	}
	if ageScryptWorkFactor > 0 {
		r.SetWorkFactor(ageScryptWorkFactor)
	}
	return ageEncryptRecipients(plain, []age.Recipient{r})
}

func encryptBackupBytes(plain []byte, mode, ageRecipientsRaw, passphrase string) ([]byte, string, error) {
	normMode, err := normalizeBackupEncryptMode(mode)
	if err != nil {
		return nil, "", err
	}
	switch normMode {
	case backupEncryptNone:
		return plain, ".json", nil
	case backupEncryptAgePubkey:
		recipients, _, err := parseAgeRecipients(ageRecipientsRaw)
		if err != nil {
			return nil, "", err
		}
		if len(recipients) == 0 {
			return nil, "", errText("请至少填写一个有效的 age 公钥（age1pq1... 或 age1...）")
		}
		out, err := ageEncryptRecipients(plain, recipients)
		if err != nil {
			return nil, "", err
		}
		return out, ".json.age", nil
	case backupEncryptAgePassphrase:
		if passphrase == "" {
			return nil, "", errText("请填写 age 加密口令")
		}
		out, err := ageEncryptPassphrase(plain, passphrase)
		if err != nil {
			return nil, "", err
		}
		return out, ".json.age", nil
	default:
		return plain, ".json", nil
	}
}

func isAgePayload(content []byte) bool {
	if bytes.HasPrefix(content, []byte(ageBinaryHeader)) {
		return true
	}
	trimmed := bytes.TrimSpace(content)
	return bytes.HasPrefix(trimmed, []byte(armor.Header))
}

func openBackupContent(content []byte, secret string) ([]byte, bool, error) {
	if !isAgePayload(content) {
		return gistOpen(content, secret)
	}
	if strings.TrimSpace(secret) == "" {
		return nil, true, errText("该备份使用 age 加密，请输入私钥（AGE-SECRET-KEY-PQ-1... / AGE-SECRET-KEY-1...）或解密口令")
	}
	var src io.Reader = bytes.NewReader(content)
	if trimmed := bytes.TrimSpace(content); bytes.HasPrefix(trimmed, []byte(armor.Header)) {
		src = armor.NewReader(bytes.NewReader(trimmed))
	}

	var identities []age.Identity
	if strings.Contains(secret, "AGE-SECRET-KEY-") {
		ids, err := age.ParseIdentities(strings.NewReader(strings.TrimSpace(secret)))
		if err != nil || len(ids) == 0 {
			return nil, true, errText("age 私钥格式无效，请检查是否完整粘贴 AGE-SECRET-KEY-PQ-1... 或 AGE-SECRET-KEY-1...")
		}
		identities = ids
	} else {
		id, err := age.NewScryptIdentity(secret)
		if err != nil {
			return nil, true, errText("age 口令格式无效")
		}
		identities = []age.Identity{id}
	}

	dec, err := age.Decrypt(src, identities...)
	if err != nil {
		return nil, true, errText("age 解密失败：私钥或口令不匹配，或文件已损坏")
	}
	plain, err := io.ReadAll(io.LimitReader(dec, gistMaxBackupBytes*2+1))
	if err != nil {
		return nil, true, errText("age 解密读取失败：私钥或口令不匹配，或文件已损坏")
	}
	if len(plain) > gistMaxBackupBytes*2 {
		return nil, true, errText("备份文件解密后超过大小限制")
	}
	return plain, true, nil
}

func (h *Handler) backupAgeKeygen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		response.WriteJSON(w, response.Err(-2, fmt.Sprintf("生成 age 密钥对失败: %v", err)))
		return
	}
	response.WriteJSON(w, response.OK(map[string]string{
		"publicKey": id.Recipient().String(),
		"secretKey": id.String(),
	}))
}
