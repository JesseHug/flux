package handler

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/armor"

	"go-backend/internal/http/response"
	"go-backend/internal/store/repo"
)

func TestBackupAgeKeygenAndRoundTrip(t *testing.T) {
	prevWF := ageScryptWorkFactor
	ageScryptWorkFactor = 12
	t.Cleanup(func() { ageScryptWorkFactor = prevWF })

	r, err := repo.Open(t.TempDir() + "/age-roundtrip.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	rec := httptest.NewRecorder()
	h.backupAgeKeygen(rec, httptest.NewRequest(http.MethodPost, "/api/v1/backup/age/keygen", nil))
	var keyRes response.R
	if err := json.Unmarshal(rec.Body.Bytes(), &keyRes); err != nil || keyRes.Code != 0 {
		t.Fatalf("keygen failed: %+v err=%v", keyRes, err)
	}
	keyData := keyRes.Data.(map[string]interface{})
	pubKey := keyData["publicKey"].(string)
	secKey := keyData["secretKey"].(string)
	if !strings.HasPrefix(pubKey, "age1pq1") || !strings.HasPrefix(secKey, "AGE-SECRET-KEY-PQ-1") {
		t.Fatalf("expected post-quantum hybrid age keypair, got pub=%q sec=%q", pubKey, secKey)
	}

	otherPQ, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	classicID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"version":"1.0","configs":{"app_name":"FLUX-AGE"}}`)

	// Mixing post-quantum and classic recipients must be rejected cleanly.
	if _, _, err := encryptBackupBytes(plain, backupEncryptAgePubkey, pubKey+"\n"+classicID.Recipient().String(), ""); err == nil || !strings.Contains(err.Error(), "不能混用") {
		t.Fatalf("expected mixed PQ/classic recipient error, got: %v", err)
	}

	// Multi-recipient PQ hybrid public key encryption & decryption.
	cipherBytes, ext, err := encryptBackupBytes(plain, backupEncryptAgePubkey, pubKey+"\n# comment\n"+otherPQ.Recipient().String(), "")
	if err != nil || ext != ".json.age" || !strings.HasPrefix(string(cipherBytes), ageBinaryHeader) {
		t.Fatalf("encrypt age_pubkey failed: ext=%q err=%v", ext, err)
	}
	if _, _, err := openBackupContent(cipherBytes, ""); err == nil || !strings.Contains(err.Error(), "age") {
		t.Fatalf("expected error on empty secret, got: %v", err)
	}
	wrongID, _ := age.GenerateHybridIdentity()
	if _, _, err := openBackupContent(cipherBytes, wrongID.String()); err == nil || !strings.Contains(err.Error(), "不匹配") {
		t.Fatalf("expected mismatch error on wrong private key, got: %v", err)
	}
	got, enc, err := openBackupContent(cipherBytes, secKey)
	if err != nil || !enc || !bytes.Equal(got, plain) {
		t.Fatalf("decrypt with first PQ identity failed: enc=%v err=%v got=%q", enc, err, got)
	}
	got2, _, err := openBackupContent(cipherBytes, otherPQ.String())
	if err != nil || !bytes.Equal(got2, plain) {
		t.Fatalf("decrypt with second PQ identity failed: err=%v got=%q", err, got2)
	}

	// Classic X25519 public key still works for users with existing keys.
	classicCipher, ext, err := encryptBackupBytes(plain, backupEncryptAgePubkey, classicID.Recipient().String(), "")
	if err != nil || ext != ".json.age" {
		t.Fatalf("classic X25519 encrypt failed: ext=%q err=%v", ext, err)
	}
	gotClassic, enc, err := openBackupContent(classicCipher, classicID.String())
	if err != nil || !enc || !bytes.Equal(gotClassic, plain) {
		t.Fatalf("classic X25519 decrypt failed: enc=%v err=%v", enc, err)
	}

	// ASCII armored age payload also opens cleanly.
	var armored bytes.Buffer
	aw := armor.NewWriter(&armored)
	w, err := age.Encrypt(aw, otherPQ.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(plain)
	_ = w.Close()
	_ = aw.Close()
	gotArmor, enc, err := openBackupContent(armored.Bytes(), otherPQ.String())
	if err != nil || !enc || !bytes.Equal(gotArmor, plain) {
		t.Fatalf("armored decrypt failed: enc=%v err=%v", enc, err)
	}

	// Passphrase mode.
	passCipher, ext, err := encryptBackupBytes(plain, backupEncryptAgePassphrase, "", "pass-123")
	if err != nil || ext != ".json.age" {
		t.Fatalf("passphrase encrypt failed: ext=%q err=%v", ext, err)
	}
	if _, _, err := openBackupContent(passCipher, "wrong-pass"); err == nil {
		t.Fatal("wrong passphrase must fail")
	}
	gotPass, enc, err := openBackupContent(passCipher, "pass-123")
	if err != nil || !enc || !bytes.Equal(gotPass, plain) {
		t.Fatalf("passphrase decrypt failed: enc=%v err=%v", enc, err)
	}

	// Legacy scrypt + AES-256-GCM envelope still decrypts through openBackupContent.
	legacy, err := gistEncrypt(plain, "legacy-pw")
	if err != nil {
		t.Fatal(err)
	}
	gotLegacy, enc, err := openBackupContent(legacy, "legacy-pw")
	if err != nil || !enc || !bytes.Equal(gotLegacy, plain) {
		t.Fatalf("legacy decrypt failed: enc=%v err=%v", enc, err)
	}
}

func TestBackupExportAndImportWithAge(t *testing.T) {
	prevWF := ageScryptWorkFactor
	ageScryptWorkFactor = 12
	t.Cleanup(func() { ageScryptWorkFactor = prevWF })

	r, err := repo.Open(t.TempDir() + "/age-export-import.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	if err := r.UpsertConfigs(map[string]string{"app_name": "BeforeAgeExport"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}

	// 1) Export encrypted with age PQ hybrid public key.
	expRec := httptest.NewRecorder()
	h.backupExport(expRec, httptest.NewRequest(http.MethodPost, "/api/v1/backup/export", strings.NewReader(
		fmt.Sprintf(`{"types":["configs"],"encryptMode":"age_pubkey","ageRecipients":%q}`, id.Recipient().String()),
	)))
	if expRec.Code != http.StatusOK {
		t.Fatalf("export status = %d body=%s", expRec.Code, expRec.Body.String())
	}
	if disp := expRec.Header().Get("Content-Disposition"); !strings.Contains(disp, "backup.json.age") {
		t.Fatalf("expected backup.json.age disposition, got %q", disp)
	}
	exportedCipher := expRec.Body.Bytes()
	if !isAgePayload(exportedCipher) {
		t.Fatalf("expected age ciphertext header, got %q", string(exportedCipher))
	}

	// Mutate DB after export.
	if err := r.UpsertConfigs(map[string]string{"app_name": "MutatedAfterExport"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// Wrong secret fails import.
	b64Cipher := base64.StdEncoding.EncodeToString(exportedCipher)
	badRec := httptest.NewRecorder()
	h.backupImport(badRec, httptest.NewRequest(http.MethodPost, "/api/v1/backup/import", strings.NewReader(
		fmt.Sprintf(`{"types":["configs"],"encryptedData":%q,"decryptSecret":"wrong"}`, b64Cipher),
	)))
	var badOut response.R
	if err := json.Unmarshal(badRec.Body.Bytes(), &badOut); err != nil || badOut.Code == 0 {
		t.Fatalf("expected import with wrong secret to fail: %+v err=%v", badOut, err)
	}

	// Import with right private key restores BeforeAgeExport.
	okRec := httptest.NewRecorder()
	h.backupImport(okRec, httptest.NewRequest(http.MethodPost, "/api/v1/backup/import", strings.NewReader(
		fmt.Sprintf(`{"types":["configs"],"encryptedData":%q,"decryptSecret":%q}`, b64Cipher, id.String()),
	)))
	var okOut response.R
	if err := json.Unmarshal(okRec.Body.Bytes(), &okOut); err != nil || okOut.Code != 0 {
		t.Fatalf("age_pubkey import failed: %+v err=%v", okOut, err)
	}
	cfg, _ := r.GetConfigByName("app_name")
	if cfg == nil || cfg.Value != "BeforeAgeExport" {
		t.Fatalf("expected app_name restored to BeforeAgeExport, got %+v", cfg)
	}

	// 2) Export & import round-trip with age passphrase.
	if err := r.UpsertConfigs(map[string]string{"app_name": "PassphraseExport"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	passExp := httptest.NewRecorder()
	h.backupExport(passExp, httptest.NewRequest(http.MethodPost, "/api/v1/backup/export", strings.NewReader(
		`{"types":["configs"],"encryptMode":"age_passphrase","encryptPassword":"my-passphrase"}`,
	)))
	if passExp.Code != http.StatusOK || !isAgePayload(passExp.Body.Bytes()) {
		t.Fatalf("passphrase export failed: status=%d", passExp.Code)
	}
	if err := r.UpsertConfigs(map[string]string{"app_name": "MutatedAgain"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	passImp := httptest.NewRecorder()
	h.backupImport(passImp, httptest.NewRequest(http.MethodPost, "/api/v1/backup/import", strings.NewReader(
		fmt.Sprintf(`{"types":["configs"],"encryptedData":%q,"decryptSecret":"my-passphrase"}`, base64.StdEncoding.EncodeToString(passExp.Body.Bytes())),
	)))
	var passOut response.R
	if err := json.Unmarshal(passImp.Body.Bytes(), &passOut); err != nil || passOut.Code != 0 {
		t.Fatalf("passphrase import failed: %+v err=%v", passOut, err)
	}
	if cfg, _ = r.GetConfigByName("app_name"); cfg == nil || cfg.Value != "PassphraseExport" {
		t.Fatalf("expected PassphraseExport restored, got %+v", cfg)
	}
}
