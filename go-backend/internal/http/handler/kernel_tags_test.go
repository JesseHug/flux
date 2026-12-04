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

func TestRealityFallbackPortConflictAndAutoAssign(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/reality-fallback.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	nodeID := seedRelayTargetNode(t, r, "offline-node", "203.0.113.5")
	_ = r.DB().Exec(`UPDATE node SET status = 0 WHERE id = ?`, nodeID)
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

	out1 := call(h.inboundCreate, `{
		"nodeId":`+jsonID(nodeID)+`,
		"kernelType":"`+k.KernelType+`",
		"name":"reality-1",
		"protocol":"vless",
		"listen":"::",
		"port":14431,
		"settings":{"flow":"xtls-rprx-vision"},
		"transport":{"type":"tcp"},
		"security":{"type":"reality","sni":"dl-cdn.alpinelinux.org","realityNoSteal":true,"realityFallbackPort":20660}
	}`)
	if out1.Code != 0 {
		t.Fatalf("create #1 failed: %+v", out1)
	}

	// Cloning/creating #2 with the colliding fallback port 20660 must auto-pick a free port.
	out2 := call(h.inboundCreate, `{
		"nodeId":`+jsonID(nodeID)+`,
		"kernelType":"`+k.KernelType+`",
		"name":"reality-2",
		"protocol":"vless",
		"listen":"::",
		"port":14432,
		"settings":{"flow":"xtls-rprx-vision"},
		"transport":{"type":"tcp"},
		"security":{"type":"reality","sni":"dl-cdn.alpinelinux.org","realityNoSteal":true,"realityFallbackPort":20660}
	}`)
	if out2.Code != 0 {
		t.Fatalf("create #2 should auto-assign free fallback port, got: %+v", out2)
	}
	id2 := int64(out2.Data.(map[string]interface{})["id"].(float64))
	row2, err := r.GetNodeInbound(id2)
	if err != nil || row2 == nil {
		t.Fatalf("get #2: %v", err)
	}
	in2, err := inboundFromModel(*row2)
	if err != nil {
		t.Fatal(err)
	}
	if in2.Security.RealityFallbackPort == 0 || in2.Security.RealityFallbackPort == 20660 {
		t.Fatalf("expected #2 to receive a free fallback port != 20660, got %d", in2.Security.RealityFallbackPort)
	}

	// Explicit conflicting update on #2 must be rejected.
	upd := call(h.inboundUpdate, `{
		"id":`+jsonID(id2)+`,
		"nodeId":`+jsonID(nodeID)+`,
		"kernelType":"`+k.KernelType+`",
		"name":"reality-2",
		"protocol":"vless",
		"listen":"::",
		"port":14432,
		"settings":{"uuid":"`+in2.Settings.UUID+`","flow":"xtls-rprx-vision"},
		"transport":{"type":"tcp"},
		"security":{"type":"reality","sni":"dl-cdn.alpinelinux.org","realityNoSteal":true,"realityFallbackPort":20660,"realityPrivateKey":"`+in2.Security.RealityPrivateKey+`","realityShortIds":["`+in2.Security.RealityShortIDs[0]+`"]}
	}`)
	if upd.Code == 0 || !strings.Contains(upd.Msg, "冲突") {
		t.Fatalf("explicit conflicting update must fail with 冲突, got: %+v", upd)
	}
}

func TestDisableIPv6InboundAllowedAfterNodeLosesIPv6(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/disable-v6.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	nodeID := seedRelayTargetNode(t, r, "v6-node", "203.0.113.5")
	if err := r.DB().Exec(`UPDATE node SET status = 0, server_ip_v4 = '203.0.113.5', server_ip_v6 = '2001:db8::5' WHERE id = ?`, nodeID).Error; err != nil {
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
		"kernelType":"`+k.KernelType+`",
		"name":"vless-v6",
		"protocol":"vless",
		"listen":"::",
		"port":14433,
		"shareAddressMode":"ipv6",
		"settings":{"flow":"xtls-rprx-vision"},
		"transport":{"type":"tcp"},
		"security":{"type":"reality","sni":"dl-cdn.alpinelinux.org"}
	}`)
	if out.Code != 0 {
		t.Fatalf("create ipv6 inbound failed: %+v", out)
	}
	id := int64(out.Data.(map[string]interface{})["id"].(float64))

	// Strip IPv6 from node and replace server_ip with an IPv4.
	if err := r.DB().Exec(`UPDATE node SET server_ip = '203.0.113.5', server_ip_v6 = NULL WHERE id = ?`, nodeID).Error; err != nil {
		t.Fatal(err)
	}

	// Patch enabled=false must succeed.
	if res := call(h.inboundPatch, `{"id":`+jsonID(id)+`,"enabled":false}`); res.Code != 0 {
		t.Fatalf("patch enabled=false after losing IPv6 failed: %+v", res)
	}

	// Re-enabling while IPv6 is missing must still be rejected.
	if res := call(h.inboundPatch, `{"id":`+jsonID(id)+`,"enabled":true}`); res.Code == 0 || !strings.Contains(res.Msg, "IPv6") {
		t.Fatalf("patch enabled=true without IPv6 must fail, got: %+v", res)
	}

	// Full inbound/update with enabled=false must also succeed.
	row, _ := r.GetNodeInbound(id)
	in, _ := inboundFromModel(*row)
	upd := call(h.inboundUpdate, `{
		"id":`+jsonID(id)+`,
		"nodeId":`+jsonID(nodeID)+`,
		"kernelType":"`+k.KernelType+`",
		"name":"vless-v6",
		"protocol":"vless",
		"listen":"::",
		"port":14433,
		"shareAddressMode":"ipv6",
		"enabled":false,
		"settings":{"uuid":"`+in.Settings.UUID+`","flow":"xtls-rprx-vision"},
		"transport":{"type":"tcp"},
		"security":{"type":"reality","sni":"dl-cdn.alpinelinux.org","realityPrivateKey":"`+in.Security.RealityPrivateKey+`","realityShortIds":["`+in.Security.RealityShortIDs[0]+`"]}
	}`)
	if upd.Code != 0 {
		t.Fatalf("update enabled=false after losing IPv6 failed: %+v", upd)
	}
}
