package contract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"go-backend/internal/auth"
)

func TestKernelInboundECHLifecycleContract(t *testing.T) {
	secret := "contract-jwt-secret"
	router, r := setupContractRouter(t, secret)
	admin, err := auth.GenerateToken(1, "admin_user", 0, secret)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	nodeID := seedKernelNode(t, r, "ech-node")
	install := kernelContractPost(t, router, admin, "/api/v1/kernel/install",
		`{"nodeId":`+jsonInt64(nodeID)+`,"kernelType":"xray","version":"latest"}`)
	if install.Code == 0 || !strings.Contains(install.Msg, "不在线") {
		t.Fatalf("offline install should report dispatch failure, got %+v", install)
	}

	// 1. Create TLS inbound with server ECH + CDN client ECH.
	createRes := kernelContractPost(t, router, admin, "/api/v1/inbound/create", `{
		"nodeId":`+jsonInt64(nodeID)+`,
		"kernelType":"xray",
		"name":"vless-ech",
		"protocol":"vless",
		"port":443,
		"transport":{"type":"ws","path":"/ech"},
		"security":{"type":"tls","sni":"cdn.example.com","certMode":"self","echEnabled":true,"echPublicName":"public-a.example.com"},
		"cdn":{"enabled":true,"domain":"cdn.example.com","echEnabled":true,"echQuerySni":"cloudflare-ech.com","echConfigList":"https://dns.alidns.com/dns-query"}
	}`)
	if createRes.Code != 0 {
		t.Fatalf("create ECH inbound: %+v", createRes)
	}
	id := mustQueryInt64(t, r, `SELECT id FROM node_inbound WHERE name = 'vless-ech'`)

	// 2. /inbound/list must hide echServerKeys and expose echKeysSet + echConfigList.
	listRes := kernelContractPost(t, router, admin, "/api/v1/inbound/list", `{}`)
	if listRes.Code != 0 {
		t.Fatalf("list: %+v", listRes)
	}
	listJSON := mustJSON(t, listRes.Data)
	if strings.Contains(listJSON, `"echServerKeys"`) || !strings.Contains(listJSON, `"echKeysSet":true`) || !strings.Contains(listJSON, `"echPublicName":"public-a.example.com"`) {
		t.Fatalf("list ECH view mismatch: %s", listJSON)
	}
	origKeys := mustQueryString(t, r, `SELECT security FROM node_inbound WHERE id = ?`, id)
	var origSec struct {
		ECHServerKeys string `json:"echServerKeys"`
	}
	if err := json.Unmarshal([]byte(origKeys), &origSec); err != nil || origSec.ECHServerKeys == "" {
		t.Fatalf("parse origKeys failed (err=%v): %s", err, origKeys)
	}

	// 3. Dry-run must redact echServerKeys.
	dryRes := kernelContractPost(t, router, admin, "/api/v1/inbound/update", `{
		"id":`+jsonInt64(id)+`,
		"dryRun":true,
		"remark":"preview-only"
	}`)
	if dryRes.Code != 0 {
		t.Fatalf("dryRun: %+v", dryRes)
	}
	dryJSON := mustJSON(t, dryRes.Data)
	if strings.Contains(dryJSON, origSec.ECHServerKeys) || !strings.Contains(dryJSON, "***REDACTED***") {
		t.Fatalf("dryRun did not redact ECH keys: %s", dryJSON)
	}

	// 4. Update without echServerKeys & unchanged echPublicName must preserve keys.
	updKeep := kernelContractPost(t, router, admin, "/api/v1/inbound/update", `{
		"id":`+jsonInt64(id)+`,
		"security":{"type":"tls","sni":"cdn.example.com","certMode":"self","echEnabled":true,"echPublicName":"public-a.example.com","echKeysSet":true}
	}`)
	if updKeep.Code != 0 {
		t.Fatalf("update preserve ECH: %+v", updKeep)
	}
	afterKeep := mustQueryString(t, r, `SELECT security FROM node_inbound WHERE id = ?`, id)
	if afterKeep != origKeys {
		t.Fatalf("update without new echServerKeys rotated keys unexpectedly:\nbefore=%s\nafter=%s", origKeys, afterKeep)
	}

	// 5. Changing echPublicName without pasting new keys must regenerate matching keys.
	updRotate := kernelContractPost(t, router, admin, "/api/v1/inbound/update", `{
		"id":`+jsonInt64(id)+`,
		"security":{"type":"tls","sni":"cdn.example.com","certMode":"self","echEnabled":true,"echPublicName":"public-b.example.com","echKeysSet":true}
	}`)
	if updRotate.Code != 0 {
		t.Fatalf("update rotate ECH publicName: %+v", updRotate)
	}
	afterRotate := mustQueryString(t, r, `SELECT security FROM node_inbound WHERE id = ?`, id)
	if afterRotate == origKeys || !strings.Contains(afterRotate, `"public-b.example.com"`) {
		t.Fatalf("changing echPublicName did not rotate keys: %s", afterRotate)
	}

	// 6. Regenerate must rotate ECH keys while keeping ECH enabled & public-b.example.com.
	regen := kernelContractPost(t, router, admin, "/api/v1/inbound/regenerate", `{"id":`+jsonInt64(id)+`}`)
	if regen.Code != 0 {
		t.Fatalf("regenerate: %+v", regen)
	}
	afterRegen := mustQueryString(t, r, `SELECT security FROM node_inbound WHERE id = ?`, id)
	if afterRegen == afterRotate || !strings.Contains(afterRegen, `"echEnabled":true`) || !strings.Contains(afterRegen, `"public-b.example.com"`) {
		t.Fatalf("regenerate did not cleanly rotate ECH keys: %s", afterRegen)
	}
}
