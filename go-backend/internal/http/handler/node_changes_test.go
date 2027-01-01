package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

func TestNodeAddressChangeRetargetsManagedRelay(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/node-changes.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	landing := seedRelayTargetNode(t, r, "landing", "198.51.100.1")
	entry := seedRelayTargetNode(t, r, "entry", "198.51.100.2")
	now := time.Now().UnixMilli()

	// Seed a kernel and wildcard-listening managed inbound on landing.
	k := &model.NodeKernel{
		NodeID: landing, KernelType: "xray", Version: "26.2.6",
		Enabled: 1, Status: kernelStatusStopped, CreatedTime: now, UpdatedTime: now,
	}
	if err := r.CreateNodeKernel(k); err != nil {
		t.Fatal(err)
	}
	in := &model.NodeInbound{
		KernelID: k.ID, NodeID: landing, Name: "vless-main", Protocol: "vless",
		Listen: "::", Port: 443, Transport: `{"type":"tcp"}`, Security: `{"type":"none"}`,
		Settings: `{"uuid":"00000000-0000-4000-8000-000000000001"}`,
		Enabled:  1, CreatedTime: now, UpdatedTime: now,
	}
	if err := r.CreateNodeInbound(in); err != nil {
		t.Fatal(err)
	}
	// Create a paused managed relay forward pointing at the old IP.
	if err := r.DB().Exec(`INSERT INTO tunnel(id, name, traffic_ratio, type, protocol, flow, created_time, updated_time, status, in_ip, inx) VALUES(50, 't50', 1, 1, 'tls', 1, ?, ?, 1, '198.51.100.2', 0)`, now, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Exec(`INSERT INTO chain_tunnel(tunnel_id, chain_type, node_id, port, strategy, inx) VALUES(50, '1', ?, 10000, 'fifo', 0)`, entry).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Exec(`INSERT INTO forward(id, user_id, user_name, name, tunnel_id, remote_addr, strategy, in_flow, out_flow, created_time, updated_time, status, quota_paused, inx) VALUES(60, 1, 'admin', 'relay-60', 50, '198.51.100.1:443', 'fifo', 0, 0, ?, ?, 0, ?, 0)`, now, now, true).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Exec(`INSERT INTO node_inbound_relay(inbound_id, forward_id, name, share_host, managed, created_time) VALUES(?, 60, 'relay-60', '', 1, ?)`, in.ID, now).Error; err != nil {
		t.Fatal(err)
	}

	// Update landing node's server IP; managed relay remote_addr must update
	// while keeping forward status=0 and quota_paused=true intact.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/node/update", bytes.NewBufferString(
		`{"id":`+jsonInt(landing)+`,"name":"landing","serverIp":"198.51.100.99"}`,
	))
	rec := httptest.NewRecorder()
	h.nodeUpdate(rec, req)
	var out response.R
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Code != 0 {
		t.Fatalf("nodeUpdate failed: %+v", out)
	}
	var fwd model.Forward
	if err := r.DB().First(&fwd, 60).Error; err != nil {
		t.Fatal(err)
	}
	if fwd.RemoteAddr != "198.51.100.99:443" {
		t.Fatalf("relay target = %q, want 198.51.100.99:443", fwd.RemoteAddr)
	}
	if fwd.Status != 0 || !fwd.QuotaPaused {
		t.Fatalf("UpdateForwardTarget mutated forward pause state: %+v", fwd)
	}
}
