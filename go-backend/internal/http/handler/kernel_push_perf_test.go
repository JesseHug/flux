package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

func resetKernelReleaseAssetCache() {
	kernelReleaseAssetCache.Lock()
	kernelReleaseAssetCache.at = map[string]time.Time{}
	kernelReleaseAssetCache.items = map[string]kernelReleaseDetail{}
	kernelReleaseAssetCache.failAt = map[string]time.Time{}
	kernelReleaseAssetCache.Unlock()
}

func TestFetchKernelReleaseDetailNegativeCacheAndSkipWhenInstalled(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	var hits atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusBadGateway)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if st := int(status.Load()); st != http.StatusOK {
			w.WriteHeader(st)
			return
		}
		_, _ = w.Write([]byte(`{"tag_name":"v1.14.6","assets":[]}`))
	}))
	defer ts.Close()

	oldBase := kernelGitHubAPIBase
	kernelGitHubAPIBase = ts.URL
	resetKernelReleaseAssetCache()
	t.Cleanup(func() {
		kernelGitHubAPIBase = oldBase
		resetKernelReleaseAssetCache()
	})

	a := newCleanupAgent(t)
	h := a.h
	k := &model.NodeKernel{
		NodeID:           1,
		KernelType:       kernel.TypeSingbox,
		Version:          "latest",
		InstalledVersion: "sing-box version 1.14.6",
		Enabled:          1,
	}
	if err := h.repo.CreateNodeKernel(k); err != nil {
		t.Fatal(err)
	}
	in := &model.NodeInbound{
		NodeID:   1,
		KernelID: k.ID,
		Name:     "vless-ws",
		Protocol: kernel.ProtocolVLESS,
		Port:     443,
		Settings: `{"uuid":"11111111-1111-4111-8111-111111111111"}`,
		Enabled:  1,
	}
	if err := h.repo.CreateNodeInbound(in); err != nil {
		t.Fatal(err)
	}

	// Routine apply when the kernel binary is already installed must not query GitHub.
	if err := h.applyKernel(k.ID, false); err != nil {
		t.Fatalf("applyKernel(install=false): %v", err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("expected 0 GitHub API calls on steady-state apply, got %d", got)
	}

	// Failed lookups must be negatively cached so repeated install retries don't stall.
	if _, err := fetchKernelReleaseDetail("SagerNet/sing-box", ""); err == nil {
		t.Fatal("expected first failing lookup to return error")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 GitHub API call after first failure, got %d", got)
	}
	if _, err := fetchKernelReleaseDetail("SagerNet/sing-box", ""); err == nil {
		t.Fatal("expected cached negative lookup to return error")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected negative cache hit (0 new HTTP requests), got total hits=%d", got)
	}

	if kernelNeedsBinaryDownload(k, false) {
		t.Fatal("expected already-installed kernel with Version=latest not to require binary download")
	}
	if !kernelNeedsBinaryDownload(k, true) {
		t.Fatal("expected install=true to require binary download")
	}
	uninstalled := &model.NodeKernel{KernelType: kernel.TypeSingbox, Version: "latest", InstalledVersion: ""}
	if !kernelNeedsBinaryDownload(uninstalled, false) {
		t.Fatal("expected empty InstalledVersion to require binary download")
	}
}

func TestSubscriptionAndNodeGroupSaveSkipNoOpPush(t *testing.T) {
	a := newCleanupAgent(t)
	h := a.h
	k := &model.NodeKernel{
		NodeID:           1,
		KernelType:       kernel.TypeXray,
		Version:          "latest",
		InstalledVersion: "Xray 1.8.0",
		Enabled:          1,
	}
	if err := h.repo.CreateNodeKernel(k); err != nil {
		t.Fatal(err)
	}
	in1 := &model.NodeInbound{
		NodeID: 1, KernelID: k.ID, Name: "in-1", Protocol: kernel.ProtocolTrojan,
		Port: 443, Settings: `{"password":"p1"}`, Enabled: 1,
	}
	in2 := &model.NodeInbound{
		NodeID: 1, KernelID: k.ID, Name: "in-2", Protocol: kernel.ProtocolTrojan,
		Port: 8443, Settings: `{"password":"p2"}`, Enabled: 1,
	}
	if err := h.repo.CreateNodeInbound(in1); err != nil {
		t.Fatal(err)
	}
	if err := h.repo.CreateNodeInbound(in2); err != nil {
		t.Fatal(err)
	}

	g := &model.NodeGroup{
		Name:        "group-a",
		InboundIDs:  formatIDList([]int64{in1.ID}),
		CreatedTime: 1,
		UpdatedTime: 1,
	}
	if err := h.repo.SaveNodeGroup(g); err != nil {
		t.Fatal(err)
	}
	sub := &model.Subscription{
		Name:          "sub-a",
		Token:         strings.Repeat("a", 32),
		UUID:          "11111111-1111-4111-8111-111111111111",
		Password:      "pw-1",
		GroupIDs:      repo.FormatGroupIDs([]int64{g.ID}),
		Enabled:       1,
		AppliedActive: 1,
	}
	if err := h.repo.SaveSubscription(sub); err != nil {
		t.Fatal(err)
	}

	// 1. Metadata-only subscription edit must NOT push KernelApply.
	before := len(a.commandsOfType("KernelApply"))
	rec := httptest.NewRecorder()
	h.subscriptionSave(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		fmt.Sprintf(`{"id":%d,"name":"sub-renamed","remark":"note","tags":["vip"]}`, sub.ID),
	)))
	if rec.Code != http.StatusOK {
		t.Fatalf("subscriptionSave status: %d", rec.Code)
	}
	if got := len(a.commandsOfType("KernelApply")); got != before {
		t.Fatalf("metadata-only subscriptionSave should push 0 KernelApply commands, pushed %d", got-before)
	}

	// 2. Metadata/options-only node group edit must NOT push KernelApply.
	rec = httptest.NewRecorder()
	h.nodeGroupSave(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		fmt.Sprintf(`{"id":%d,"name":"group-renamed","sourceAll":false,"inboundIds":[%d],"options":{"prefix":"[HK] "}}`, g.ID, in1.ID),
	)))
	if rec.Code != http.StatusOK {
		t.Fatalf("nodeGroupSave status: %d", rec.Code)
	}
	if got := len(a.commandsOfType("KernelApply")); got != before {
		t.Fatalf("metadata-only nodeGroupSave should push 0 KernelApply commands, pushed %d", got-before)
	}

	// 3. Adding an inbound to the group must push KernelApply for the affected inbound's kernel.
	rec = httptest.NewRecorder()
	h.nodeGroupSave(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		fmt.Sprintf(`{"id":%d,"name":"group-renamed","sourceAll":false,"inboundIds":[%d,%d],"options":{"prefix":"[HK] "}}`, g.ID, in1.ID, in2.ID),
	)))
	if rec.Code != http.StatusOK {
		t.Fatalf("nodeGroupSave adding inbound status: %d", rec.Code)
	}
	if got := len(a.commandsOfType("KernelApply")); got != before+1 {
		t.Fatalf("adding inbound to group should push 1 KernelApply, pushed %d", got-before)
	}

	// 4. Overlapping group share must not mask another subscription losing an inbound.
	g2 := &model.NodeGroup{
		Name:        "group-b",
		InboundIDs:  formatIDList([]int64{in1.ID}),
		CreatedTime: 1,
		UpdatedTime: 1,
	}
	if err := h.repo.SaveNodeGroup(g2); err != nil {
		t.Fatal(err)
	}
	sub2 := &model.Subscription{
		Name:          "sub-b",
		Token:         strings.Repeat("b", 32),
		UUID:          "22222222-2222-4222-8222-222222222222",
		Password:      "pw-2",
		GroupIDs:      repo.FormatGroupIDs([]int64{g.ID, g2.ID}),
		Enabled:       1,
		AppliedActive: 1,
	}
	if err := h.repo.SaveSubscription(sub2); err != nil {
		t.Fatal(err)
	}
	beforeRemove := len(a.commandsOfType("KernelApply"))
	rec = httptest.NewRecorder()
	h.nodeGroupSave(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		fmt.Sprintf(`{"id":%d,"name":"group-renamed","sourceAll":false,"inboundIds":[%d]}`, g.ID, in2.ID),
	)))
	if rec.Code != http.StatusOK {
		t.Fatalf("nodeGroupSave removing overlapping inbound status: %d", rec.Code)
	}
	if got := len(a.commandsOfType("KernelApply")); got != beforeRemove+1 {
		t.Fatalf("removing in1 from g1 when sub1 loses in1 must still push KernelApply, pushed %d", got-beforeRemove)
	}
}

func setupMultiNodeMockHandler(t *testing.T, r *repo.Repository, nodeCount int, reply func(int64, cleanupAgentCommand) (bool, string)) *Handler {
	t.Helper()
	server := ws.NewServer(r, "test-jwt-secret")
	var onlineCount atomic.Int32
	allOnline := make(chan struct{})
	server.SetNodeOnlineHook(func(int64) {
		if onlineCount.Add(1) == int32(nodeCount) {
			close(allOnline)
		}
	})
	ts := httptest.NewServer(http.HandlerFunc(server.ServeHTTP))
	t.Cleanup(ts.Close)

	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	for i := 1; i <= nodeCount; i++ {
		nodeID := int64(i)
		secret := fmt.Sprintf("concurrent-node-%d", i)
		if err := r.DB().Create(&model.Node{ID: nodeID, Name: fmt.Sprintf("node-%d", i), Secret: secret, ServerIP: "127.0.0.1", Port: "30000", Status: 1}).Error; err != nil {
			t.Fatal(err)
		}
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"?type=1&secret="+secret, nil)
		if err != nil {
			t.Fatal(err)
		}
		crypto, err := security.NewAESCrypto(secret)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(id int64, c *websocket.Conn, cr *security.AESCrypto) {
			defer wg.Done()
			for {
				_, payload, err := c.ReadMessage()
				if err != nil {
					return
				}
				var envelope struct {
					Encrypted bool   `json:"encrypted"`
					Data      string `json:"data"`
				}
				if err := json.Unmarshal(payload, &envelope); err != nil {
					return
				}
				if envelope.Encrypted {
					payload, err = cr.Decrypt(envelope.Data)
					if err != nil {
						return
					}
				}
				var cmd cleanupAgentCommand
				if err := json.Unmarshal(payload, &cmd); err != nil {
					return
				}
				ok, msg := true, ""
				if reply != nil {
					ok, msg = reply(id, cmd)
				}
				if err := c.WriteJSON(map[string]interface{}{"type": cmd.Type, "requestId": cmd.RequestID, "success": ok, "message": msg}); err != nil {
					return
				}
			}
		}(nodeID, conn, crypto)
		t.Cleanup(func() { _ = conn.Close() })
	}

	select {
	case <-allOnline:
	case <-time.After(3 * time.Second):
		t.Fatal("mock nodes did not all come online")
	}
	return &Handler{repo: r, wsServer: server}
}

func TestApplyKernelsForInboundsRunsConcurrently(t *testing.T) {
	r, err := repo.Open(filepath.Join(t.TempDir(), "concurrent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	const nodeCount = 3
	var inFlight, maxInFlight atomic.Int32
	doneBarrier := make(chan struct{})
	var arrived atomic.Int32

	h := setupMultiNodeMockHandler(t, r, nodeCount, func(_ int64, cmd cleanupAgentCommand) (bool, string) {
		if cmd.Type != "KernelApply" {
			return true, ""
		}
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if arrived.Add(1) == nodeCount {
			close(doneBarrier)
		} else {
			select {
			case <-doneBarrier:
			case <-time.After(1500 * time.Millisecond):
				inFlight.Add(-1)
				return false, "barrier timeout (commands ran serially)"
			}
		}
		inFlight.Add(-1)
		return true, ""
	})

	var inboundIDs []int64
	for i := 1; i <= nodeCount; i++ {
		k := &model.NodeKernel{
			NodeID:           int64(i),
			KernelType:       kernel.TypeXray,
			Version:          "latest",
			InstalledVersion: "Xray 1.8.0",
			Enabled:          1,
		}
		if err := h.repo.CreateNodeKernel(k); err != nil {
			t.Fatal(err)
		}
		in := &model.NodeInbound{
			NodeID: int64(i), KernelID: k.ID, Name: fmt.Sprintf("in-%d", i),
			Protocol: kernel.ProtocolTrojan, Port: 443, Settings: `{"password":"p"}`, Enabled: 1,
		}
		if err := h.repo.CreateNodeInbound(in); err != nil {
			t.Fatal(err)
		}
		inboundIDs = append(inboundIDs, in.ID)
	}

	if err := h.applyKernelsForInbounds(inboundIDs); err != nil {
		t.Fatalf("applyKernelsForInbounds failed: %v", err)
	}
	if got := maxInFlight.Load(); got < nodeCount {
		t.Fatalf("expected %d concurrent KernelApply RPCs, max observed in-flight=%d", nodeCount, got)
	}
}
