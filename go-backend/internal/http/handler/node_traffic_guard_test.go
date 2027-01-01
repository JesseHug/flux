package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

func TestTrafficGuardThresholdAndApply(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/guard.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	id := seedRelayTargetNode(t, r, "quota-node", "198.51.100.10")
	if err := r.UpdateNodeColumns(id, map[string]interface{}{
		"traffic_guard":     true,
		"traffic_quota_gb":  int64(10),
		"traffic_calc":      model.TrafficCalcUp,
		"traffic_reset_day": 1,
	}); err != nil {
		t.Fatal(err)
	}
	n, _ := r.GetNodeByID(id)
	if shouldPauseTraffic(*n, nodeTraffic{Up: 9 << 30, Down: 20 << 30}) {
		t.Fatal("upload-only quota must not trigger on download")
	}
	if !shouldPauseTraffic(*n, nodeTraffic{Up: 10 << 30, Down: 0}) {
		t.Fatal("upload-only quota must trigger at threshold")
	}

	// Simulate failed send: records traffic_guard_error without marking paused.
	if err := h.applyTrafficGuard(*n, true, func() error { return http.ErrServerClosed }); err == nil {
		t.Fatal("expected send error")
	}
	n, _ = r.GetNodeByID(id)
	if n.TrafficPaused || n.TrafficGuardError == "" {
		t.Fatalf("failed apply state unexpected: %+v", n)
	}

	// Simulate successful pause & resume.
	if err := h.applyTrafficGuard(*n, true, func() error { return nil }); err != nil {
		t.Fatalf("pause apply failed: %v", err)
	}
	n, _ = r.GetNodeByID(id)
	if !n.TrafficPaused || n.TrafficGuardError != "" {
		t.Fatalf("paused state unexpected: %+v", n)
	}
	if err := h.applyTrafficGuard(*n, false, func() error { return nil }); err != nil {
		t.Fatalf("resume apply failed: %v", err)
	}
	n, _ = r.GetNodeByID(id)
	if n.TrafficPaused || n.TrafficGuardError != "" {
		t.Fatalf("resumed state unexpected: %+v", n)
	}
}

func TestNodeCreateRejectsInvalidTrafficGuardAndRollsBack(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/guard-tx.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	post := func(body string) response.R {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/node/create", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		h.nodeCreate(rec, req)
		var out response.R
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v %s", err, rec.Body.String())
		}
		return out
	}

	// Guard without quota must roll back the entire node insert.
	res := post(`{"name":"bad-guard","serverIp":"198.51.100.20","trafficGuard":true,"trafficQuotaGb":0}`)
	if res.Code == 0 || !strings.Contains(res.Msg, "每月额度") {
		t.Fatalf("expected quota error, got %+v", res)
	}
	// Guard on lite mode must roll back as well.
	res = post(`{"name":"lite-guard","serverIp":"198.51.100.21","forwardMode":"lite","trafficGuard":true,"trafficQuotaGb":100}`)
	if res.Code == 0 || !strings.Contains(res.Msg, "Agent") {
		t.Fatalf("expected lite mode rejection, got %+v", res)
	}
	// Guard on nftables mode must roll back.
	res = post(`{"name":"nft-guard","serverIp":"198.51.100.22","forwardMode":"nftables","trafficGuard":true,"trafficQuotaGb":100}`)
	if res.Code == 0 {
		t.Fatalf("expected nftables rejection, got %+v", res)
	}
	nodes, err := r.ListNodes()
	if err != nil || len(nodes) != 0 {
		t.Fatalf("failed creates must roll back cleanly, got %d nodes (err=%v)", len(nodes), err)
	}

	// Updating an older agent node (< 3.6.16) to enable guard must fail atomically.
	id := seedRelayTargetNode(t, r, "old-agent", "198.51.100.23")
	if err := r.DB().Exec(`UPDATE node SET version = '3.6.15' WHERE id = ?`, id).Error; err != nil {
		t.Fatal(err)
	}
	updReq := httptest.NewRequest(http.MethodPost, "/api/v1/node/update", bytes.NewBufferString(
		`{"id":`+jsonInt(id)+`,"name":"renamed-should-rollback","serverIp":"198.51.100.23","trafficGuard":true,"trafficQuotaGb":50}`,
	))
	updRec := httptest.NewRecorder()
	h.nodeUpdate(updRec, updReq)
	var updOut response.R
	if err := json.Unmarshal(updRec.Body.Bytes(), &updOut); err != nil {
		t.Fatal(err)
	}
	if updOut.Code == 0 || !strings.Contains(updOut.Msg, "3.6.16") {
		t.Fatalf("expected version error, got %+v", updOut)
	}
	old, _ := r.GetNodeByID(id)
	if old.Name != "old-agent" || old.TrafficGuard {
		t.Fatalf("failed update leaked partial writes: %+v", old)
	}
}

func TestMonthlyResetPreservesManuallyPausedForwards(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/fwd-reset.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	now := time.Now().UnixMilli()
	if err := r.DB().Exec(`INSERT INTO "user"(id, "user", pwd, role_id, exp_time, flow, in_flow, out_flow, flow_reset_time, num, created_time, status) VALUES(10, 'alice', 'hash', 1, 0, 100, 0, 0, 0, 10, ?, 1)`, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Exec(`INSERT INTO forward(id, user_id, user_name, name, tunnel_id, remote_addr, strategy, in_flow, out_flow, created_time, updated_time, status, quota_paused, inx) VALUES
		(1, 10, 'alice', 'manual-paused', 1, '198.51.100.1:443', 'fifo', 0, 0, ?, ?, 0, ?, 0),
		(2, 10, 'alice', 'quota-paused', 1, '198.51.100.2:443', 'fifo', 0, 0, ?, ?, 0, ?, 1)`,
		now, now, false, now, now, true).Error; err != nil {
		t.Fatal(err)
	}
	forQuota, err := r.ListUserForwardsForQuota(10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(forQuota) != 1 || forQuota[0].ID != 2 {
		t.Fatalf("ListUserForwardsForQuota(0) = %+v, want only id=2", forQuota)
	}
	users, err := r.ListUsersWithQuotaPausedForwards()
	if err != nil || len(users) != 1 || users[0].ID != 10 {
		t.Fatalf("ListUsersWithQuotaPausedForwards = %+v err=%v", users, err)
	}
	// Resetting monthly flow must not touch manually paused forward 1.
	h.resetMonthlyFlow(time.Now())
	var f1 model.Forward
	if err := r.DB().First(&f1, 1).Error; err != nil {
		t.Fatal(err)
	}
	if f1.Status != 0 || f1.QuotaPaused {
		t.Fatalf("manual forward mutated: %+v", f1)
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
