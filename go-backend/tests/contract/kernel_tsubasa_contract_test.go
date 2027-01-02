package contract_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go-backend/internal/auth"
)

func TestKernelTsubasaLifecycleAndSubscriptionContract(t *testing.T) {
	secret := "contract-jwt-secret"
	router, r := setupContractRouter(t, secret)
	admin, err := auth.GenerateToken(1, "admin_user", 0, secret)
	if err != nil {
		t.Fatalf("token: %v", err)
	}

	// 1. Capabilities include Tsubasa with udp + auto transports.
	caps := kernelContractPost(t, router, admin, "/api/v1/kernel/capabilities", `{}`)
	if caps.Code != 0 {
		t.Fatalf("capabilities: %+v", caps)
	}
	capsJSON := mustJSON(t, caps.Data)
	if !strings.Contains(capsJSON, `"type":"tsubasa"`) || !strings.Contains(capsJSON, `"type":"auto"`) {
		t.Fatalf("capabilities missing tsubasa: %s", capsJSON)
	}

	nodeID := seedKernelNode(t, r, "tsubasa-node")
	if err := r.DB().Exec(`UPDATE node SET version = '3.6.15' WHERE id = ?`, nodeID).Error; err != nil {
		t.Fatal(err)
	}
	// Agent older than 4.0.0 must be rejected.
	oldAgent := kernelContractPost(t, router, admin, "/api/v1/kernel/install",
		`{"nodeId":`+jsonInt64(nodeID)+`,"kernelType":"tsubasa","version":"314.72"}`)
	if oldAgent.Code == 0 || !strings.Contains(oldAgent.Msg, "4.0.0") {
		t.Fatalf("expected agent version error, got %+v", oldAgent)
	}

	// Lite node must be rejected even with 4.0.0.
	if err := r.DB().Exec(`UPDATE node SET version = '4.0.0', forward_mode = 'lite' WHERE id = ?`, nodeID).Error; err != nil {
		t.Fatal(err)
	}
	liteRes := kernelContractPost(t, router, admin, "/api/v1/kernel/install",
		`{"nodeId":`+jsonInt64(nodeID)+`,"kernelType":"tsubasa","version":"314.72"}`)
	if liteRes.Code == 0 || !strings.Contains(liteRes.Msg, "轻量模式") {
		t.Fatalf("expected lite mode error, got %+v", liteRes)
	}

	// Switch back to normal 4.0.0 node and register kernel (offline install fails dispatch after registering).
	if err := r.DB().Exec(`UPDATE node SET version = '4.0.0', forward_mode = 'gost' WHERE id = ?`, nodeID).Error; err != nil {
		t.Fatal(err)
	}
	regRes := kernelContractPost(t, router, admin, "/api/v1/kernel/install",
		`{"nodeId":`+jsonInt64(nodeID)+`,"kernelType":"tsubasa","version":"314.72"}`)
	if regRes.Code == 0 || !strings.Contains(regRes.Msg, "不在线") {
		t.Fatalf("expected offline dispatch error after registering tsubasa, got %+v", regRes)
	}

	// 2. Create first Tsubasa inbound (auto-allocates 10.9.0.1/24).
	c1 := kernelContractPost(t, router, admin, "/api/v1/inbound/create", `{
		"nodeId":`+jsonInt64(nodeID)+`,
		"kernelType":"tsubasa",
		"name":"tsub-1",
		"protocol":"tsubasa",
		"port":15300,
		"transport":{"type":"auto"},
		"settings":{"password":"tsub-owner-pw-1","tsubasaLook":"quic","tsubasaLookSite":"www.example.org:443"}
	}`)
	if c1.Code != 0 {
		t.Fatalf("create tsub-1: %+v", c1)
	}
	s1 := mustQueryString(t, r, `SELECT settings FROM node_inbound WHERE name = 'tsub-1'`)
	if !strings.Contains(s1, `"10.9.0.1/24"`) {
		t.Fatalf("expected auto-allocated 10.9.0.1/24, got %s", s1)
	}

	// 3. Create second Tsubasa inbound (auto-allocates 10.9.1.1/24).
	c2 := kernelContractPost(t, router, admin, "/api/v1/inbound/create", `{
		"nodeId":`+jsonInt64(nodeID)+`,
		"kernelType":"tsubasa",
		"name":"tsub-2",
		"protocol":"tsubasa",
		"port":15301,
		"transport":{"type":"udp"},
		"settings":{"password":"tsub-owner-pw-2"}
	}`)
	if c2.Code != 0 {
		t.Fatalf("create tsub-2: %+v", c2)
	}
	s2 := mustQueryString(t, r, `SELECT settings FROM node_inbound WHERE name = 'tsub-2'`)
	if !strings.Contains(s2, `"10.9.1.1/24"`) {
		t.Fatalf("expected auto-allocated 10.9.1.1/24, got %s", s2)
	}

	// 4. Overlapping tunAddr must be rejected.
	cOverlap := kernelContractPost(t, router, admin, "/api/v1/inbound/create", `{
		"nodeId":`+jsonInt64(nodeID)+`,
		"kernelType":"tsubasa",
		"name":"tsub-overlap",
		"protocol":"tsubasa",
		"port":15302,
		"transport":{"type":"udp"},
		"settings":{"password":"tsub-owner-pw-3","tsubasaTunAddr":"10.9.0.1/24"}
	}`)
	if cOverlap.Code == 0 || !strings.Contains(cOverlap.Msg, "冲突") {
		t.Fatalf("expected subnet overlap error, got %+v", cOverlap)
	}

	// 5. Subscription export for yamabiko UA and ?format=tsubasa; Clash filters it out.
	id1 := mustQueryInt64(t, r, `SELECT id FROM node_inbound WHERE name = 'tsub-1'`)
	id2 := mustQueryInt64(t, r, `SELECT id FROM node_inbound WHERE name = 'tsub-2'`)
	grpRes := kernelContractPost(t, router, admin, "/api/v1/subscription/group/save",
		`{"name":"tsub-group","inboundIds":[`+jsonInt64(id1)+`,`+jsonInt64(id2)+`]}`)
	if grpRes.Code != 0 {
		t.Fatalf("create node group: %+v", grpRes)
	}
	grpID := mustQueryInt64(t, r, `SELECT id FROM node_group WHERE name = 'tsub-group'`)
	subRes := kernelContractPost(t, router, admin, "/api/v1/subscription/save",
		`{"name":"sub-tsubasa","enabled":true,"groupIds":[`+jsonInt64(grpID)+`]}`)
	if subRes.Code != 0 {
		t.Fatalf("create subscription: %+v", subRes)
	}
	token := mustQueryString(t, r, `SELECT token FROM subscription WHERE name = 'sub-tsubasa'`)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/open_api/sub/"+token, nil)
	req.Header.Set("User-Agent", "yamabiko/1.0")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "tsubasa://") || !strings.Contains(rec.Body.String(), "look=quic") {
		t.Fatalf("yamabiko sub unexpected: status=%d body=%s", rec.Code, rec.Body.String())
	}

	clashReq := httptest.NewRequest(http.MethodGet, "/api/v1/open_api/sub/"+token+"?format=clash", nil)
	clashRec := httptest.NewRecorder()
	router.ServeHTTP(clashRec, clashReq)
	if clashRec.Code != http.StatusOK || !strings.Contains(clashRec.Body.String(), `type: "tsubasa"`) || !strings.Contains(clashRec.Body.String(), "tsub-1") {
		t.Fatalf("clash sub must export tsubasa: %s", clashRec.Body.String())
	}

	stashReq := httptest.NewRequest(http.MethodGet, "/api/v1/open_api/sub/"+token+"?format=stash", nil)
	stashRec := httptest.NewRecorder()
	router.ServeHTTP(stashRec, stashReq)
	if stashRec.Code != http.StatusOK || strings.Contains(stashRec.Body.String(), "tsub-1") {
		t.Fatalf("stash sub must filter out tsubasa: %s", stashRec.Body.String())
	}

	// 6. External import of tsubasa:// link works.
	imp := kernelContractPost(t, router, admin, "/api/v1/inbound/import", `{
		"links":"tsubasa://imported-secret@198.51.100.88:15300?transport=faketcp-auto&look=quic&hello=browser&sni=www.example.org&ip=10.9.9.2/24#Imported-Tsubasa"
	}`)
	if imp.Code != 0 {
		t.Fatalf("import tsubasa link: %+v", imp)
	}
}
