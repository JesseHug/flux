package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gorilla/websocket"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
	"gorm.io/gorm"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newSubscriptionRetryAgent(t *testing.T, failCommand string, fail *atomic.Bool) *cleanupAgent {
	t.Helper()
	r, err := repo.Open(filepath.Join(t.TempDir(), "cleanup.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	const secret = "cleanup-regression-node"
	if err := r.DB().Create(&model.Node{ID: 1, Name: "relay", Secret: secret, ServerIP: "127.0.0.1", Port: "30000", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	server := ws.NewServer(r, "test-jwt-secret")
	online := make(chan struct{})
	server.SetNodeOnlineHook(func(int64) { close(online) })
	serverDone := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(serverDone)
		server.ServeHTTP(w, req)
	}))
	t.Cleanup(ts.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"?type=1&secret="+secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	crypto, err := security.NewAESCrypto(secret)
	if err != nil {
		t.Fatal(err)
	}
	a := &cleanupAgent{h: &Handler{repo: r, wsServer: server}}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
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
				t.Errorf("decode command envelope: %v", err)
				return
			}
			if envelope.Encrypted {
				payload, err = crypto.Decrypt(envelope.Data)
				if err != nil {
					t.Errorf("decrypt command: %v", err)
					return
				}
			}
			var command cleanupAgentCommand
			if err := json.Unmarshal(payload, &command); err != nil {
				t.Errorf("decode command: %v", err)
				return
			}
			a.mu.Lock()
			a.commands = append(a.commands, command)
			a.mu.Unlock()
			if err := conn.WriteJSON(map[string]interface{}{"type": command.Type, "requestId": command.RequestID, "success": !(command.Type == failCommand && fail.Load()), "message": "injected temporary agent failure"}); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		<-readerDone
		<-serverDone
	})
	select {
	case <-online:
	case <-time.After(3 * time.Second):
		t.Fatal("mock node did not come online")
	}
	a.probe(t)
	return a
}

func TestSubscriptionStateRetriesAfterKernelFailure(t *testing.T) {
	for _, disable := range []bool{true, false} {
		name := "restore"
		if disable {
			name = "quota-cutoff"
		}
		t.Run(name, func(t *testing.T) {
			var fail atomic.Bool
			fail.Store(true)
			a := newSubscriptionRetryAgent(t, "KernelApply", &fail)
			h := a.h
			now := time.Now()
			k := &model.NodeKernel{NodeID: 1, KernelType: "xray", Version: "latest", Enabled: 1}
			if err := h.repo.CreateNodeKernel(k); err != nil {
				t.Fatal(err)
			}
			in := &model.NodeInbound{NodeID: 1, KernelID: k.ID, Name: "retry-in", Protocol: "trojan", Port: 443, Settings: `{"password":"owner-pw"}`, Enabled: 1}
			if err := h.repo.DB().Create(in).Error; err != nil {
				t.Fatal(err)
			}
			previous, want := 0, 1
			used := int64(0)
			if disable {
				previous, want, used = 1, 0, 200
			}
			g := &model.NodeGroup{Name: "all", SourceAll: 1, CreatedTime: 1, UpdatedTime: 1}
			if err := h.repo.SaveNodeGroup(g); err != nil {
				t.Fatal(err)
			}
			s := &model.Subscription{Name: "retry-user", Token: "retry-token", Password: "user-password", GroupIDs: repo.FormatGroupIDs([]int64{g.ID}), Enabled: 1, AppliedActive: previous, TrafficLimit: 100, UploadBytes: used}
			if err := h.repo.SaveSubscription(s); err != nil {
				t.Fatal(err)
			}
			h.syncSubscriptions(now)
			first := len(a.commandsOfType("KernelApply"))
			if first == 0 {
				t.Fatal("kernel command not attempted")
			}
			got, err := h.repo.GetSubscription(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.AppliedActive != previous {
				t.Errorf("failed apply marked as complete: got %d want %d", got.AppliedActive, previous)
			}
			fail.Store(false)
			h.syncSubscriptions(now.Add(time.Minute))
			second := len(a.commandsOfType("KernelApply"))
			if second <= first {
				t.Fatalf("missing retry: %d -> %d", first, second)
			}
			got, err = h.repo.GetSubscription(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.AppliedActive != want {
				t.Fatalf("successful retry did not update applied state: %d", got.AppliedActive)
			}
			h.syncSubscriptions(now.Add(2 * time.Minute))
			if third := len(a.commandsOfType("KernelApply")); third != second {
				t.Fatalf("acknowledged state retried: %d -> %d", second, third)
			}
		})
	}
}

func TestApplySubscriptionKernelsPropagatesInboundLookupFailure(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/lookup.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r, "test")
	injected := errors.New("temporary inbound lookup failure")
	if err := r.DB().Callback().Query().Before("gorm:query").Register("test:inbound-query", func(tx *gorm.DB) {
		if tx.Statement.Table == "node_inbound" {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.applyKernelsForInbounds([]int64{1}); !errors.Is(err, injected) {
		t.Fatalf("lookup failure was acknowledged: %v", err)
	}
}

func TestSubscriptionMutationsRetryAfterKernelFailure(t *testing.T) {
	setup := func(t *testing.T, fail *atomic.Bool) (*cleanupAgent, int64) {
		t.Helper()
		fail.Store(true)
		a := newSubscriptionRetryAgent(t, "KernelApply", fail)
		h := a.h
		k := &model.NodeKernel{NodeID: 1, KernelType: "xray", Version: "latest", Enabled: 1}
		if err := h.repo.CreateNodeKernel(k); err != nil {
			t.Fatal(err)
		}
		in := &model.NodeInbound{NodeID: 1, KernelID: k.ID, Name: "retry-in", Protocol: "trojan", Port: 443, Settings: `{"password":"owner-pw"}`, Enabled: 1}
		if err := h.repo.DB().Create(in).Error; err != nil {
			t.Fatal(err)
		}
		g := &model.NodeGroup{Name: "all", SourceAll: 1, CreatedTime: 1, UpdatedTime: 1}
		if err := h.repo.SaveNodeGroup(g); err != nil {
			t.Fatal(err)
		}
		s := &model.Subscription{
			Name: "retry-sub", Token: strings.Repeat("r", 32),
			UUID: "11111111-1111-4111-8111-111111111111", Password: "initial-password",
			GroupIDs: repo.FormatGroupIDs([]int64{g.ID}), Enabled: 1, AppliedActive: 1,
		}
		if err := h.repo.SaveSubscription(s); err != nil {
			t.Fatal(err)
		}
		return a, s.ID
	}

	t.Run("subscriptionSave disable keeps AppliedActive pending until retry succeeds", func(t *testing.T) {
		var fail atomic.Bool
		a, subID := setup(t, &fail)
		h := a.h
		rec := httptest.NewRecorder()
		h.subscriptionSave(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
			fmt.Sprintf(`{"id":%d,"enabled":false}`, subID),
		)))
		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected HTTP status: %d", rec.Code)
		}
		got, _ := h.repo.GetSubscription(subID)
		if got.Enabled != 0 || got.AppliedActive != 1 {
			t.Fatalf("save failure must keep AppliedActive=1 for retry, got enabled=%d applied=%d", got.Enabled, got.AppliedActive)
		}
		beforeRecover := len(a.commandsOfType("KernelApply"))
		fail.Store(false)
		h.syncSubscriptions(time.Now())
		if after := len(a.commandsOfType("KernelApply")); after <= beforeRecover {
			t.Fatalf("expected syncSubscriptions to retry disabled push: %d -> %d", beforeRecover, after)
		}
		got, _ = h.repo.GetSubscription(subID)
		if got.AppliedActive != 0 {
			t.Fatalf("expected AppliedActive=0 after retry, got %d", got.AppliedActive)
		}
	})

	t.Run("subscriptionBatch disable retries via syncSubscriptions", func(t *testing.T) {
		var fail atomic.Bool
		a, subID := setup(t, &fail)
		h := a.h
		rec := httptest.NewRecorder()
		h.subscriptionBatch(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
			fmt.Sprintf(`{"ids":[%d],"action":"disable"}`, subID),
		)))
		got, _ := h.repo.GetSubscription(subID)
		if got.Enabled != 0 || got.AppliedActive != 1 {
			t.Fatalf("batch disable failure must keep AppliedActive=1, got enabled=%d applied=%d", got.Enabled, got.AppliedActive)
		}
		fail.Store(false)
		h.syncSubscriptions(time.Now())
		got, _ = h.repo.GetSubscription(subID)
		if got.AppliedActive != 0 {
			t.Fatalf("expected AppliedActive=0 after batch retry, got %d", got.AppliedActive)
		}
	})

	t.Run("subscriptionReset rotated credentials retry via syncSubscriptions", func(t *testing.T) {
		var fail atomic.Bool
		a, subID := setup(t, &fail)
		h := a.h
		rec := httptest.NewRecorder()
		h.subscriptionReset(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(
			fmt.Sprintf(`{"id":%d}`, subID),
		)))
		got, _ := h.repo.GetSubscription(subID)
		if got.Password == "initial-password" {
			t.Fatal("reset did not rotate subscription password")
		}
		if got.AppliedActive != 0 {
			t.Fatalf("failed credential push must mark AppliedActive=0 to force retry, got %d", got.AppliedActive)
		}
		fail.Store(false)
		h.syncSubscriptions(time.Now())
		got, _ = h.repo.GetSubscription(subID)
		if got.AppliedActive != 1 {
			t.Fatalf("expected AppliedActive=1 after reset retry, got %d", got.AppliedActive)
		}
	})
}
