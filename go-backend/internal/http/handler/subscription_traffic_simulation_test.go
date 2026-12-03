package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

type simNodeAgent struct {
	mu           sync.Mutex
	nftAvailable bool
	nftError     string
	epoch        string
	users        map[string]int64 // "<subID>:<dir>" -> cumulative bytes
	statsCapable bool
	statsEpoch   string
	statsUsers   map[string]int64 // "<subID>:<dir>" -> cumulative bytes
	applyCount   int
	lastPayload  map[string]interface{}
}

func (a *simNodeAgent) handle(cmd cleanupAgentCommand) (bool, interface{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch cmd.Type {
	case "KernelApply":
		a.applyCount++
		_ = remarshal(cmd.Data, &a.lastPayload)
		hash, _ := a.lastPayload["hash"].(string)
		return true, map[string]interface{}{
			"type":       a.lastPayload["type"],
			"running":    true,
			"enabled":    a.lastPayload["enabled"],
			"configHash": hash,
			"version":    "1.0.0",
		}
	case "KernelStatus":
		var uList []map[string]interface{}
		for key, val := range a.users {
			var id int64
			var dir string
			if _, err := fmt.Sscanf(key, "%d:%s", &id, &dir); err == nil {
				uList = append(uList, map[string]interface{}{"id": id, "dir": dir, "bytes": val})
			}
		}
		var suList []map[string]interface{}
		for key, val := range a.statsUsers {
			var id int64
			var dir string
			if _, err := fmt.Sscanf(key, "%d:%s", &id, &dir); err == nil {
				suList = append(suList, map[string]interface{}{"id": id, "dir": dir, "bytes": val})
			}
		}
		return true, map[string]interface{}{
			"kernels":      []interface{}{},
			"nftAvailable": a.nftAvailable,
			"nftError":     a.nftError,
			"epoch":        a.epoch,
			"users":        uList,
			"statsCapable": a.statsCapable,
			"statsEpoch":   a.statsEpoch,
			"statsUsers":   suList,
		}
	default:
		return true, map[string]interface{}{}
	}
}

func (a *simNodeAgent) addNft(subID, up, down int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.users == nil {
		a.users = map[string]int64{}
	}
	a.users[fmt.Sprintf("%d:up", subID)] += up
	a.users[fmt.Sprintf("%d:down", subID)] += down
}

func (a *simNodeAgent) addStats(subID, up, down int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.statsUsers == nil {
		a.statsUsers = map[string]int64{}
	}
	a.statsUsers[fmt.Sprintf("%d:up", subID)] += up
	a.statsUsers[fmt.Sprintf("%d:down", subID)] += down
}

func (a *simNodeAgent) activeUserCountInLastApply(subID int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	files, ok := a.lastPayload["files"].([]interface{})
	if !ok || len(files) == 0 {
		return false
	}
	f0, _ := files[0].(map[string]interface{})
	content, _ := f0["content"].(string)
	return strings.Contains(content, fmt.Sprintf("u%d", subID))
}

func connectSimAgents(t *testing.T, r *repo.Repository, specs map[int64]string, responder func(nodeID int64, cmd cleanupAgentCommand) (bool, interface{})) *ws.Server {
	t.Helper()
	server := ws.NewServer(r, "sim-jwt-secret")
	var mu sync.Mutex
	onlineMap := map[int64]chan struct{}{}
	for nodeID := range specs {
		onlineMap[nodeID] = make(chan struct{})
	}
	server.SetNodeOnlineHook(func(nodeID int64) {
		mu.Lock()
		ch := onlineMap[nodeID]
		mu.Unlock()
		if ch != nil {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		server.ServeHTTP(w, req)
	}))
	t.Cleanup(ts.Close)

	h := &Handler{repo: r, wsServer: server}
	for nodeID, secret := range specs {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"?type=1&secret="+secret, nil)
		if err != nil {
			t.Fatalf("dial node %d: %v", nodeID, err)
		}
		crypto, err := security.NewAESCrypto(secret)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		nid := nodeID
		go func() {
			defer close(done)
			for {
				_, payload, err := conn.ReadMessage()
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
					payload, err = crypto.Decrypt(envelope.Data)
					if err != nil {
						return
					}
				}
				var cmd cleanupAgentCommand
				if err := json.Unmarshal(payload, &cmd); err != nil {
					return
				}
				ok, data := responder(nid, cmd)
				_ = conn.WriteJSON(map[string]interface{}{
					"type":      cmd.Type,
					"requestId": cmd.RequestID,
					"success":   ok,
					"data":      data,
				})
			}
		}()
		t.Cleanup(func() {
			_ = conn.Close()
			<-done
		})

		select {
		case <-onlineMap[nodeID]:
		case <-time.After(3 * time.Second):
			t.Fatalf("node %d did not come online", nodeID)
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, err := h.sendNodeCommandWithTimeout(nodeID, "KernelStatus", map[string]interface{}{}, time.Second, false, false); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %d session not registered", nodeID)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return server
}

// Scenario 1 + 2: Multi-node concurrent polling across KVM (nft) + LXC (Xray StatsService),
// transient nft error while StatsEpoch changes, plus subTraffic history byte conservation.
func TestSimMultiNodeConcurrentPollingAndHistoryConservation(t *testing.T) {
	r, err := repo.Open(filepath.Join(t.TempDir(), "sim-multi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	now := time.Now().UnixMilli()
	secrets := map[int64]string{1: "sec-1", 2: "sec-2", 3: "sec-3"}
	nodes := []model.Node{
		{ID: 1, Name: "hk-kvm", Secret: secrets[1], ServerIP: "198.51.100.1", Port: "30001", Status: 1},
		{ID: 2, Name: "jp-kvm", Secret: secrets[2], ServerIP: "198.51.100.2", Port: "30002", Status: 1},
		{ID: 3, Name: "us-lxc", Secret: secrets[3], ServerIP: "198.51.100.3", Port: "30003", Status: 1, StatsCapable: 1, NftError: "Operation not permitted"},
	}
	for i := range nodes {
		if err := r.DB().Create(&nodes[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	for nid, kt := range map[int64]string{1: "xray", 2: "singbox", 3: "xray"} {
		k := &model.NodeKernel{NodeID: nid, KernelType: kt, Version: "latest", Enabled: 1, Status: "running", CreatedTime: now, UpdatedTime: now}
		if err := r.CreateNodeKernel(k); err != nil {
			t.Fatal(err)
		}
		in := &model.NodeInbound{NodeID: nid, KernelID: k.ID, Name: kt + "-in", Protocol: "vless", Port: 443, Settings: `{"uuid":"00000000-0000-4000-8000-000000000000"}`, Enabled: 1, CreatedTime: now, UpdatedTime: now}
		if err := r.DB().Create(in).Error; err != nil {
			t.Fatal(err)
		}
	}
	g := &model.NodeGroup{Name: "all", SourceAll: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.SaveNodeGroup(g); err != nil {
		t.Fatal(err)
	}
	alice := &model.Subscription{
		Name: "Alice", Token: strings.Repeat("a", 32),
		UUID: "11111111-1111-4111-8111-111111111111", Password: "pa",
		GroupIDs: repo.FormatGroupIDs([]int64{g.ID}), Enabled: 1, AppliedActive: 1, CreatedTime: now, UpdatedTime: now, TrafficSince: now,
	}
	bob := &model.Subscription{
		Name: "Bob", Token: strings.Repeat("b", 32),
		UUID: "22222222-2222-4222-8222-222222222222", Password: "pb",
		GroupIDs: repo.FormatGroupIDs([]int64{g.ID}), Enabled: 1, AppliedActive: 1, CreatedTime: now, UpdatedTime: now, TrafficSince: now,
	}
	if err := r.SaveSubscription(alice); err != nil {
		t.Fatal(err)
	}
	if err := r.SaveSubscription(bob); err != nil {
		t.Fatal(err)
	}

	agents := map[int64]*simNodeAgent{
		1: {nftAvailable: true, epoch: "kvm1-e1"},
		2: {nftAvailable: true, epoch: "kvm2-e1"},
		3: {nftAvailable: false, nftError: "Operation not permitted", statsCapable: true, statsEpoch: "lxc3-s1"},
	}
	wsSrv := connectSimAgents(t, r, secrets, func(nid int64, cmd cleanupAgentCommand) (bool, interface{}) {
		return agents[nid].handle(cmd)
	})
	h := &Handler{repo: r, wsServer: wsSrv}

	// Wave 1: Alice uses all 3 nodes; Bob uses node 1 and node 3.
	agents[1].addNft(alice.ID, 1_000_000, 9_000_000)
	agents[2].addNft(alice.ID, 500_000, 4_500_000)
	agents[3].addStats(alice.ID, 250_000, 2_750_000)
	agents[1].addNft(bob.ID, 100_000, 400_000)
	agents[3].addStats(bob.ID, 50_000, 150_000)

	var wg sync.WaitGroup
	for _, nid := range []int64{1, 2, 3} {
		id := nid
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.pollNodeKernels(id, false)
		}()
	}
	wg.Wait()

	// Wave 2 (Bug B regression): Node 1 transiently loses nft while Xray StatsUsers still reports s1;
	// Node 2 reboots nft (new epoch kvm2-e2); Node 3 keeps accumulating lxc3-s1.
	agents[1].mu.Lock()
	agents[1].nftAvailable = false
	agents[1].nftError = "transient nft timeout"
	agents[1].statsCapable = true
	agents[1].statsEpoch = "kvm1-s1"
	agents[1].mu.Unlock()
	agents[1].addStats(alice.ID, 12_000, 34_000)

	agents[2].mu.Lock()
	agents[2].epoch = "kvm2-e2"
	agents[2].users = map[string]int64{}
	agents[2].mu.Unlock()
	agents[2].addNft(alice.ID, 300_000, 1_200_000)
	agents[3].addStats(alice.ID, 100_000, 900_000)

	for _, nid := range []int64{1, 2, 3} {
		h.pollNodeKernels(nid, false)
	}

	// Wave 3: Node 1 recovers nft STILL carrying original epoch kvm1-e1 with +200k/+800k more traffic!
	// Prior to Bug B fix, kvm1-e1 would have been retired into counter_epoch during Wave 2 and silently dropped!
	agents[1].mu.Lock()
	agents[1].nftAvailable = true
	agents[1].nftError = ""
	agents[1].mu.Unlock()
	agents[1].addNft(alice.ID, 200_000, 800_000)
	h.pollNodeKernels(1, false)

	gotAlice, _ := r.GetSubscription(alice.ID)
	wantAliceUp := int64(1_000_000 + 500_000 + 250_000 + 12_000 + 300_000 + 100_000 + 200_000)
	wantAliceDown := int64(9_000_000 + 4_500_000 + 2_750_000 + 34_000 + 1_200_000 + 900_000 + 800_000)
	if gotAlice.UploadBytes != wantAliceUp || gotAlice.DownloadBytes != wantAliceDown {
		t.Fatalf("Alice traffic = %d/%d, want exact %d/%d", gotAlice.UploadBytes, gotAlice.DownloadBytes, wantAliceUp, wantAliceDown)
	}
	gotBob, _ := r.GetSubscription(bob.ID)
	if gotBob.UploadBytes != 150_000 || gotBob.DownloadBytes != 550_000 {
		t.Fatalf("Bob traffic = %d/%d, want exact 150000/550000", gotBob.UploadBytes, gotBob.DownloadBytes)
	}

	// Verify 15-min history table sums identically in UTC+8 and UTC.
	rows, err := r.ListSubscriptionTraffic(alice.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, offsetMin := range []int{0, 480, 330} {
		view := subTraffic(rows, "day", time.Now().In(time.FixedZone("", offsetMin*60)))
		if view.Up != wantAliceUp || view.Down != wantAliceDown {
			t.Fatalf("tz=%d history view %d/%d != exact %d/%d", offsetMin, view.Up, view.Down, wantAliceUp, wantAliceDown)
		}
	}
}

// Scenario 3 (Bug A regression): Minimal VPS with nft missing ("未安装 nftables，无法统计流量")
// must automatically enable Xray StatsService and NOT falsely mark Xray as unmetered.
func TestSimMinimalVPSWithoutNftUsesXrayStatsService(t *testing.T) {
	r, err := repo.Open(filepath.Join(t.TempDir(), "sim-nonft.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	now := time.Now().UnixMilli()
	secrets := map[int64]string{1: "min-vps-secret"}
	if err := r.DB().Create(&model.Node{ID: 1, Name: "minimal-debian", Secret: secrets[1], ServerIP: "198.51.100.10", Port: "30001", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	k := &model.NodeKernel{NodeID: 1, KernelType: "xray", Version: "latest", Enabled: 1, Status: "running", ConfigHash: "initial-hash", AppliedHash: "initial-hash", CreatedTime: now, UpdatedTime: now}
	if err := r.CreateNodeKernel(k); err != nil {
		t.Fatal(err)
	}
	in := &model.NodeInbound{NodeID: 1, KernelID: k.ID, Name: "x-vless", Protocol: "vless", Port: 443, Settings: `{"uuid":"00000000-0000-4000-8000-000000000000"}`, Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.DB().Create(in).Error; err != nil {
		t.Fatal(err)
	}
	g := &model.NodeGroup{Name: "all", SourceAll: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.SaveNodeGroup(g); err != nil {
		t.Fatal(err)
	}
	sub := &model.Subscription{
		Name: "min-user", Token: strings.Repeat("m", 32),
		UUID: "11111111-1111-4111-8111-111111111111", Password: "pm",
		GroupIDs: repo.FormatGroupIDs([]int64{g.ID}), Enabled: 1, AppliedActive: 1, CreatedTime: now, UpdatedTime: now, TrafficSince: now,
	}
	if err := r.SaveSubscription(sub); err != nil {
		t.Fatal(err)
	}

	agent := &simNodeAgent{
		nftAvailable: false,
		nftError:     "未安装 nftables，无法统计流量",
		statsCapable: true,
		statsEpoch:   "min-s1",
	}
	agent.addStats(sub.ID, 123_456, 654_321)
	wsSrv := connectSimAgents(t, r, secrets, func(nid int64, cmd cleanupAgentCommand) (bool, interface{}) {
		return agent.handle(cmd)
	})
	h := &Handler{repo: r, wsServer: wsSrv}

	h.pollNodeKernels(1, false)
	got, _ := r.GetSubscription(sub.ID)
	if got.UploadBytes != 123_456 || got.DownloadBytes != 654_321 {
		t.Fatalf("expected Xray stats 123456/654321 when nft missing, got %d/%d", got.UploadBytes, got.DownloadBytes)
	}
	payload, _, err := h.buildKernelApplyPayload(k)
	if err != nil {
		t.Fatal(err)
	}
	if payload["statsAddr"] != "127.0.0.1:19850" {
		t.Fatalf("expected Xray StatsAddr enabled when nft binary missing, got %v", payload["statsAddr"])
	}
	c, _ := h.loadSubContext()
	view := h.subscriptionView(got, c, time.Now())
	if len(view.UnmeteredIDs) != 0 {
		t.Fatalf("Xray with StatsCapable=1 must NOT be marked unmetered when nft binary missing: %v", view.UnmeteredIDs)
	}
}

// Scenario 4: Quota cutoff revokes credentials on live nodes, out-of-order late poll is rejected
// after reset, openSubscription shows quota notice, and monthly ResetDay drains unpolled bytes then restores.
func TestSimQuotaCutoffOutOfOrderResetAndMonthlyRestore(t *testing.T) {
	r, err := repo.Open(filepath.Join(t.TempDir(), "sim-quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	nowTime := time.Now()
	now := nowTime.UnixMilli()
	secrets := map[int64]string{1: "q1-sec"}
	if err := r.DB().Create(&model.Node{ID: 1, Name: "qnode", Secret: secrets[1], ServerIP: "198.51.100.20", Port: "30001", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	k := &model.NodeKernel{NodeID: 1, KernelType: "singbox", Version: "latest", Enabled: 1, Status: "running", CreatedTime: now, UpdatedTime: now}
	if err := r.CreateNodeKernel(k); err != nil {
		t.Fatal(err)
	}
	in := &model.NodeInbound{NodeID: 1, KernelID: k.ID, Name: "sb-vless", Protocol: "vless", Port: 443, Settings: `{"uuid":"00000000-0000-4000-8000-000000000000"}`, Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.DB().Create(in).Error; err != nil {
		t.Fatal(err)
	}
	g := &model.NodeGroup{Name: "all", SourceAll: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.SaveNodeGroup(g); err != nil {
		t.Fatal(err)
	}
	alice := &model.Subscription{
		Name: "Alice", Token: strings.Repeat("q", 32),
		UUID: "11111111-1111-4111-8111-111111111111", Password: "pa",
		GroupIDs: repo.FormatGroupIDs([]int64{g.ID}), Enabled: 1, AppliedActive: 1,
		TrafficLimit: 1000, ResetDay: 1, TrafficResetTime: time.Date(2025, 1, 1, 0, 0, 0, 0, nowTime.Location()).UnixMilli(),
		CreatedTime: now, UpdatedTime: now, TrafficSince: now,
	}
	// Fake future ResetDay for step 1 so syncSubscriptions tests quota cutoff before monthly reset.
	alice.ResetDay = 0
	bob := &model.Subscription{
		Name: "Bob", Token: strings.Repeat("w", 32),
		UUID: "22222222-2222-4222-8222-222222222222", Password: "pb",
		GroupIDs: repo.FormatGroupIDs([]int64{g.ID}), Enabled: 1, AppliedActive: 1,
		TrafficLimit: 10000, CreatedTime: now, UpdatedTime: now, TrafficSince: now,
	}
	if err := r.SaveSubscription(alice); err != nil {
		t.Fatal(err)
	}
	if err := r.SaveSubscription(bob); err != nil {
		t.Fatal(err)
	}

	agent := &simNodeAgent{nftAvailable: true, epoch: "q-e1"}
	wsSrv := connectSimAgents(t, r, secrets, func(nid int64, cmd cleanupAgentCommand) (bool, interface{}) {
		return agent.handle(cmd)
	})
	h := &Handler{repo: r, wsServer: wsSrv, notifier: newNotifier()}

	// Reserve a stale sequence number before Alice exceeds quota to simulate a slow/delayed RPC reply.
	staleSeq, err := r.NextCounterSnapshot(1, "kernel")
	if err != nil {
		t.Fatal(err)
	}

	// Alice exceeds quota (400+700 = 1100 >= 1000); Bob uses 500.
	agent.addNft(alice.ID, 400, 700)
	agent.addNft(bob.ID, 100, 400)
	h.pollNodeKernels(1, false)

	gotAlice, _ := r.GetSubscription(alice.ID)
	if !subOverQuota(gotAlice) || gotAlice.AppliedActive != 0 {
		t.Fatalf("Alice should be cut off and synced AppliedActive=0: over=%v applied=%d", subOverQuota(gotAlice), gotAlice.AppliedActive)
	}
	if agent.activeUserCountInLastApply(alice.ID) || !agent.activeUserCountInLastApply(bob.ID) {
		t.Fatalf("kernel apply must revoke Alice while keeping Bob: payload=%+v", agent.lastPayload)
	}
	// openSubscription returns placeholder over-quota notice (base64 contains URL-encoded ss:// link).
	subRec := httptest.NewRecorder()
	h.openSubscription(subRec, httptest.NewRequest(http.MethodGet, "/api/v1/open_api/sub/"+alice.Token+"?format=clash", nil))
	if subRec.Code != http.StatusOK || !strings.Contains(subRec.Body.String(), "流量已用完") {
		t.Fatalf("unexpected openSubscription over-quota response (%d): %s", subRec.Code, subRec.Body.String())
	}
	// Also test /api/v1/user/subscription/list status check.
	if st := subStatus(gotAlice, time.Now()); st != "over_quota" {
		t.Fatalf("expected user status over_quota, got %q", st)
	}

	// Unpolled bytes arrive right before ResetDay fires -> reset drains them, zeroes counters, clears alerts, restores Alice!
	agent.addNft(alice.ID, 50, 50)
	h.notifier.alertOnce(fmt.Sprintf("subflow:%d:full", alice.ID))
	resetDay := nowTime.Day()
	if resetDay > 28 {
		resetDay = 1
	}
	if err := r.DB().Model(&model.Subscription{}).Where("id = ?", alice.ID).Updates(map[string]interface{}{
		"reset_day":          resetDay,
		"traffic_reset_time": nowTime.AddDate(0, -1, 0).UnixMilli(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	h.syncSubscriptions(nowTime)

	gotAlice, _ = r.GetSubscription(alice.ID)
	if gotAlice.UploadBytes != 0 || gotAlice.DownloadBytes != 0 || gotAlice.AppliedActive != 1 {
		t.Fatalf("after monthly reset Alice must be zeroed and restored: %+v", gotAlice)
	}
	if !agent.activeUserCountInLastApply(alice.ID) {
		t.Fatal("Alice credentials were not restored to kernel after monthly reset")
	}
	// Stale pre-reset out-of-order reply using staleSeq must be ignored by ApplyCounterSnapshot.
	appliedStale, err := r.ApplyCounterSnapshot(1, "kernel", staleSeq, "q-e1", func(tx *repo.Repository) error {
		return tx.ApplySubscriptionCounterSamples(1, "q-e1", []repo.SubscriptionCounterSample{
			{SubscriptionID: alice.ID, Direction: "up", Bytes: 999_999},
		}, time.Now().UnixMilli())
	})
	if err != nil || appliedStale {
		t.Fatalf("stale sequence %d must be rejected (applied=%v err=%v)", staleSeq, appliedStale, err)
	}
	gotAlice, _ = r.GetSubscription(alice.ID)
	if gotAlice.UploadBytes != 0 {
		t.Fatalf("stale late reply corrupted post-reset upload traffic: %d", gotAlice.UploadBytes)
	}
	if !h.notifier.alertOnce(fmt.Sprintf("subflow:%d:full", alice.ID)) {
		t.Fatal("monthly reset failed to clear previous subflow alert")
	}
}

// Scenario 5 (Bug E regression): Backup export from running panel + restore into fresh DB
// preserves live subscription counter baselines so post-restore node poll counts ONLY the delta!
func TestSimBackupRestorePreservesSubscriptionCounterBaselines(t *testing.T) {
	now := time.Now().UnixMilli()
	srcRepo, err := repo.Open(filepath.Join(t.TempDir(), "src.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srcRepo.Close() })

	if err := srcRepo.DB().Create(&model.Node{ID: 1, Name: "live", Secret: "live-sec", ServerIP: "198.51.100.30", Port: "30001", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	srcAgent := &simNodeAgent{nftAvailable: true, epoch: "live-e1"}
	srcWS := connectSimAgents(t, srcRepo, map[int64]string{1: "live-sec"}, func(nid int64, cmd cleanupAgentCommand) (bool, interface{}) {
		return srcAgent.handle(cmd)
	})
	k := &model.NodeKernel{NodeID: 1, KernelType: "xray", Version: "latest", Enabled: 1, Status: "running", CreatedTime: now, UpdatedTime: now}
	_ = srcRepo.CreateNodeKernel(k)
	_ = srcRepo.DB().Create(&model.NodeInbound{NodeID: 1, KernelID: k.ID, Name: "vless", Protocol: "vless", Port: 443, Settings: `{"uuid":"00000000-0000-4000-8000-000000000000"}`, Enabled: 1, CreatedTime: now, UpdatedTime: now}).Error
	g := &model.NodeGroup{Name: "all", SourceAll: 1, CreatedTime: now, UpdatedTime: now}
	_ = srcRepo.SaveNodeGroup(g)
	alice := &model.Subscription{
		Name: "Alice", Token: strings.Repeat("z", 32),
		UUID: "11111111-1111-4111-8111-111111111111", Password: "pa",
		GroupIDs: repo.FormatGroupIDs([]int64{g.ID}), Enabled: 1, AppliedActive: 1, CreatedTime: now, UpdatedTime: now, TrafficSince: now,
	}
	_ = srcRepo.SaveSubscription(alice)

	srcH := &Handler{repo: srcRepo, wsServer: srcWS}
	srcAgent.addNft(alice.ID, 30_000_000, 70_000_000)
	srcH.pollNodeKernels(1, false)
	// Simulate an empty kernel apply poll (kernel still reports live counters before backup).
	backup, err := srcRepo.ExportPartial([]string{"nodes", "inbounds"})
	if err != nil {
		t.Fatal(err)
	}

	// Fresh DB (migrates default subscription at ID=1, while Alice in src was ID=2).
	dstRepo, err := repo.Open(filepath.Join(t.TempDir(), "dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dstRepo.Close() })
	if _, err := dstRepo.Import(backup, []string{"nodes", "inbounds"}); err != nil {
		t.Fatal(err)
	}

	// Node keeps running and accumulates +5MB up / +10MB down before reconnecting to restored panel.
	srcAgent.addNft(alice.ID, 5_000_000, 10_000_000)
	dstWS := connectSimAgents(t, dstRepo, map[int64]string{1: "live-sec"}, func(nid int64, cmd cleanupAgentCommand) (bool, interface{}) {
		return srcAgent.handle(cmd)
	})
	dstH := &Handler{repo: dstRepo, wsServer: dstWS}
	dstH.pollNodeKernels(1, false)

	restoredAlice, err := dstRepo.GetSubscriptionByToken(alice.Token)
	if err != nil || restoredAlice == nil {
		t.Fatalf("restored subscription missing: %v", err)
	}
	if restoredAlice.ID != alice.ID {
		t.Fatalf("expected preserved subscription id=%d so live node user marks match, got %d", alice.ID, restoredAlice.ID)
	}
	if restoredAlice.UploadBytes != 35_000_000 || restoredAlice.DownloadBytes != 80_000_000 {
		t.Fatalf("backup restore double-counted live counters: got %d/%d, want exact 35000000/80000000", restoredAlice.UploadBytes, restoredAlice.DownloadBytes)
	}
}

// Scenario 6: Complex rendered topologies preserve per-user marks across Direct, Split
// (direct/proxy/block), Chained Via, Outbound IP Strategy, 443 SNI Port Mux, and Xray SS2022.
func TestSimComplexTopologiesPreserveUserMarksAndCredentials(t *testing.T) {
	u := kernel.User{ID: 12, UUID: "11111111-1111-4111-8111-111111111111", Password: "user-secret"}
	via := kernel.Endpoint{
		Host: "198.51.100.99", Port: 8443, Direct: true,
		Proxy: kernel.Proxy{"type": "trojan", "server": "198.51.100.99", "port": 8443, "password": "hop", "sni": "hop.example.com"},
	}
	viaSplit := kernel.Endpoint{
		Host: "198.51.100.100", Port: 9443, Direct: true,
		Proxy: kernel.Proxy{"type": "ss", "server": "198.51.100.100", "port": 9443, "cipher": "aes-256-gcm", "password": "spw"},
	}

	insXray := []kernel.Inbound{
		{
			ID: 1, Protocol: kernel.ProtocolVLESS, Listen: "127.0.0.1", Port: 41001, // simulating 443 SNI mux loopback listener
			OutboundIPStrategy: kernel.OutboundIPv4Only,
			Settings:           kernel.Settings{UUID: "00000000-0000-4000-8000-000000000001"},
			Security:           kernel.Security{Type: kernel.SecurityReality, SNI: "www.example.com", RealityDest: "www.example.com:443", RealityPrivateKey: "k", RealityShortIDs: []string{"ab"}},
			Via:                &via,
			Split: []kernel.SplitRule{
				{Categories: []string{"cn"}, Action: kernel.SplitDirect},
				{Domains: []string{"openai.com"}, Action: kernel.SplitProxy, OutboundID: 88, Via: &viaSplit},
				{Categories: []string{"ads"}, Action: kernel.SplitBlock},
			},
			Users: []kernel.User{u},
		},
		{
			ID: 2, Protocol: kernel.ProtocolShadowsocks, Port: 8388,
			OutboundIPStrategy: kernel.OutboundPreferIPv6,
			Settings:           kernel.Settings{Method: "2022-blake3-aes-128-gcm", Password: "c2VydmVyc2VydmVyc2VydmVy", SSSubscriptionUsers: true},
			Users:              []kernel.User{u},
		},
	}
	rx, err := kernel.Render(kernel.TypeXray, insXray)
	if err != nil {
		t.Fatalf("render xray complex: %v", err)
	}
	if !slices.Equal(rx.UserMarks, []int64{12}) {
		t.Fatalf("xray UserMarks = %v, want [12]", rx.UserMarks)
	}
	cfgX := rx.Files[0].Content
	markStr := fmt.Sprintf(`"mark": %d`, kernel.UserMark(12))
	// Must appear on: direct user outbound, via-1-u12, via-1-s2-u12, prefer-ipv6 direct clone, prefer-ipv6 udp clone.
	if strings.Count(cfgX, markStr) < 4 {
		t.Fatalf("expected user mark across direct/chain/split/ip-strategy outbounds, got count=%d:\n%s", strings.Count(cfgX, markStr), cfgX)
	}
	if !strings.Contains(cfgX, "u12@flux") || !strings.Contains(cfgX, `"via-1-u12"`) || !strings.Contains(cfgX, `"via-1-s2-u12"`) {
		t.Fatalf("missing user-scoped chain/split tags in xray config:\n%s", cfgX)
	}

	insSB := []kernel.Inbound{
		{
			ID: 3, Protocol: kernel.ProtocolHysteria2, Port: 443,
			OutboundIPStrategy: kernel.OutboundPreferIPv4,
			Settings:           kernel.Settings{Password: "owner", ObfsPassword: "sala"},
			Security:           kernel.Security{Type: kernel.SecurityTLS, SNI: "h.example.com", CertPEM: "c", KeyPEM: "k"},
			Via:                &via,
			Split:              []kernel.SplitRule{{Domains: []string{"anthropic.com"}, Action: kernel.SplitProxy, OutboundID: 88, Via: &viaSplit}},
			Users:              []kernel.User{u},
		},
	}
	rsb, err := kernel.Render(kernel.TypeSingbox, insSB)
	if err != nil {
		t.Fatalf("render singbox complex: %v", err)
	}
	if !slices.Equal(rsb.UserMarks, []int64{12}) {
		t.Fatalf("singbox UserMarks = %v, want [12]", rsb.UserMarks)
	}
	cfgSB := rsb.Files[0].Content
	sbMarkStr := fmt.Sprintf(`"routing_mark": %d`, kernel.UserMark(12))
	if strings.Count(cfgSB, sbMarkStr) < 2 || !strings.Contains(cfgSB, `"via-3-u12"`) || !strings.Contains(cfgSB, `"via-3-s1-u12"`) {
		t.Fatalf("missing user routing_mark in singbox chain/split outbounds:\n%s", cfgSB)
	}
}

var _ = atomic.Bool{}
var _ = bytes.Buffer{}
