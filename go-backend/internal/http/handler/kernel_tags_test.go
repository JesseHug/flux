package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go-backend/internal/http/response"
	"go-backend/internal/store/repo"
)

func TestInboundTags(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/tags.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	call := func(fn http.HandlerFunc, body string) response.R {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		var out response.R
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	out := call(h.inboundImport, `{"links":"trojan://pw@t.example.com:443#T\nanytls://pw@5.6.7.8:8443#A","tags":[" 出站 ","落地","出站",""]}`)
	if out.Code != 0 {
		t.Fatalf("import: %+v", out)
	}
	rows, _ := r.ListNodeInbounds()
	if len(rows) != 2 || rows[0].Tags != "出站,落地" || rows[1].Tags != "出站,落地" {
		t.Fatalf("imported nodes carry the trimmed, de-duplicated tags: %+v", rows)
	}

	if out := call(h.inboundTags, `{"ids":[`+jsonID(rows[0].ID)+`],"tags":["香港"]}`); out.Code != 0 {
		t.Fatalf("set tags: %+v", out)
	}
	got, _ := r.GetNodeInbound(rows[0].ID)
	other, _ := r.GetNodeInbound(rows[1].ID)
	if got.Tags != "香港" || other.Tags != "出站,落地" {
		t.Fatalf("only the given inbound changes: %q %q", got.Tags, other.Tags)
	}

	// Editing the node keeps its tags.
	if out := call(h.inboundExternalUpdate, `{"id":`+jsonID(got.ID)+`,"name":"T2","host":"t.example.com","port":443}`); out.Code != 0 {
		t.Fatalf("edit: %+v", out)
	}
	if got, _ = r.GetNodeInbound(got.ID); got.Tags != "香港" || got.Name != "T2" {
		t.Fatalf("edit must not clear tags: %+v", got)
	}

	for _, body := range []string{
		`{"ids":[` + jsonID(got.ID) + `],"tags":["a,b"]}`,
		`{"ids":[` + jsonID(got.ID) + `],"tags":["` + strings.Repeat("长", 21) + `"]}`,
		`{"ids":[],"tags":["a"]}`,
		`{"ids":[999999],"tags":["a"]}`,
	} {
		if out := call(h.inboundTags, body); out.Code == 0 {
			t.Fatalf("%s must be rejected", body)
		}
	}

	if out := call(h.inboundTags, `{"ids":[`+jsonID(got.ID)+`,`+jsonID(other.ID)+`],"tags":[]}`); out.Code != 0 {
		t.Fatalf("clear: %+v", out)
	}
	rows, _ = r.ListNodeInbounds()
	if rows[0].Tags != "" || rows[1].Tags != "" {
		t.Fatalf("tags cleared: %+v", rows)
	}
}

func TestInboundUpdatePreservesRealityFallbackPortAndAllowsViewFields(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/inbound-update.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	nodeID := seedRelayTargetNode(t, r, "offline-node", "203.0.113.5")
	if err := r.DB().Exec(`UPDATE node SET status = 0 WHERE id = ?`, nodeID).Error; err != nil {
		t.Fatal(err)
	}
	k := seedChainKernel(t, r, nodeID, "xray")

	call := func(fn http.HandlerFunc, body string) response.R {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		var out response.R
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
		}
		return out
	}

	out := call(h.inboundCreate, `{
		"nodeId":`+jsonID(nodeID)+`,
		"kernelType":"xray",
		"name":"reality-nosteal",
		"protocol":"vless",
		"listen":"::",
		"port":14431,
		"settings":{"flow":"xtls-rprx-vision"},
		"transport":{"type":"tcp"},
		"security":{"type":"reality","sni":"dl-cdn.alpinelinux.org","realityNoSteal":true},
		"extra":""
	}`)
	if out.Code != 0 {
		t.Fatalf("create reality inbound: %+v", out)
	}
	rows, err := r.ListNodeInbounds()
	if err != nil || len(rows) != 1 {
		t.Fatalf("list inbounds: %v %+v", err, rows)
	}
	firstIn, err := inboundFromModel(rows[0])
	if err != nil || firstIn.Security.RealityFallbackPort == 0 {
		t.Fatalf("expected non-zero RealityFallbackPort, got %+v err=%v", firstIn.Security, err)
	}
	origFallbackPort := firstIn.Security.RealityFallbackPort

	// Round-tripping muxPort and security.certPemSet must be accepted by DisallowUnknownFields,
	// and omitting security.realityFallbackPort must preserve the existing fallback port.
	out = call(h.inboundUpdate, `{
		"id":`+jsonID(rows[0].ID)+`,
		"nodeId":`+jsonID(nodeID)+`,
		"kernelType":"`+k.KernelType+`",
		"name":"reality-nosteal-edited",
		"protocol":"vless",
		"listen":"::",
		"port":14431,
		"muxPort":25001,
		"settings":{"uuid":"`+firstIn.Settings.UUID+`","flow":"xtls-rprx-vision"},
		"transport":{"type":"tcp"},
		"security":{
			"type":"reality",
			"sni":"dl-cdn.alpinelinux.org",
			"fingerprint":"firefox",
			"certPemSet":false,
			"realityPrivateKey":"`+firstIn.Security.RealityPrivateKey+`",
			"realityShortIds":["`+firstIn.Security.RealityShortIDs[0]+`"],
			"realityNoSteal":true
		},
		"extra":""
	}`)
	if out.Code != 0 {
		t.Fatalf("update inbound failed: %+v", out)
	}
	updated, err := r.GetNodeInbound(rows[0].ID)
	if err != nil || updated == nil {
		t.Fatalf("get updated inbound: %v", err)
	}
	afterIn, err := inboundFromModel(*updated)
	if err != nil {
		t.Fatal(err)
	}
	if afterIn.Security.RealityFallbackPort != origFallbackPort {
		t.Fatalf("RealityFallbackPort changed on edit: got %d want %d", afterIn.Security.RealityFallbackPort, origFallbackPort)
	}
	if afterIn.Security.Fingerprint != "firefox" {
		t.Fatalf("expected updated fingerprint=firefox, got %q", afterIn.Security.Fingerprint)
	}
}
