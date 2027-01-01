package kernel

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type fakeTsubasaControl struct {
	mu          sync.Mutex
	users       []tsubasaUserStat
	reloadResp  tsubasaReloadResponse
	reloadErr   string
	reloadCalls int
	lastPeers   string
	peersPath   string
	ln          net.Listener
	srv         *http.Server
}

func startFakeTsubasaControl(t *testing.T, sockPath, peersPath string) *fakeTsubasaControl {
	t.Helper()
	_ = os.Remove(sockPath)
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	fc := &fakeTsubasaControl{peersPath: peersPath, ln: ln}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/users", func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		users := append([]tsubasaUserStat(nil), fc.users...)
		fc.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(users)
	})
	mux.HandleFunc("/v1/reload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		b, _ := os.ReadFile(fc.peersPath)
		fc.mu.Lock()
		fc.reloadCalls++
		fc.lastPeers = string(b)
		errMsg := fc.reloadErr
		resp := fc.reloadResp
		fc.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if errMsg != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": errMsg})
			return
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	fc.srv = &http.Server{Handler: mux}
	go func() { _ = fc.srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = fc.srv.Close()
		_ = os.Remove(sockPath)
	})
	return fc
}

func TestTsubasaStatsDeltaAndRestart(t *testing.T) {
	baseDir := t.TempDir()
	m := NewManager(baseDir)
	runDir := m.runDir("tsubasa")
	sockPath := filepath.Join(runDir, "tsubasa-1.sock")
	peersPath := filepath.Join(runDir, "tsubasa-1-peers.toml")
	fc := startFakeTsubasaControl(t, sockPath, peersPath)

	fakeProc := &process{running: true}
	inst := &instance{
		req: ApplyRequest{
			Type:    "tsubasa",
			Enabled: true,
			Processes: []ProcessSpec{
				{Name: "tsubasa-1", Args: []string{"-control", "unix:" + sockPath}},
			},
		},
		procs: []*process{fakeProc},
		logs:  &logRing{},
	}
	m.instances["tsubasa"] = inst

	// Poll 1: default is ignored; u1 accumulates 1000 up / 2500 down.
	fc.mu.Lock()
	fc.users = []tsubasaUserStat{
		{Name: "default", BytesFromClient: 9999, BytesToClient: 9999, Since: "2027-01-01T00:00:00Z"},
		{Name: "u1", BytesFromClient: 1000, BytesToClient: 2500, Since: "2027-01-01T00:00:00Z"},
	}
	fc.mu.Unlock()
	m.drainTsubasaStats(inst)

	st := m.Status("")
	if st.StatsCapable {
		t.Fatal("tsubasa alone must not set StatsCapable=true (that flag is for Xray StatsService)")
	}
	if len(st.StatsUsers) != 2 ||
		st.StatsUsers[0] != (UserCounter{ID: 1, Dir: "down", Bytes: 2500}) ||
		st.StatsUsers[1] != (UserCounter{ID: 1, Dir: "up", Bytes: 1000}) {
		t.Fatalf("unexpected stats after poll 1: %+v", st.StatsUsers)
	}

	// Poll 2: monotonic increase adds only the delta.
	fc.mu.Lock()
	fc.users[1].BytesFromClient = 1400
	fc.users[1].BytesToClient = 4000
	fc.mu.Unlock()
	m.drainTsubasaStats(inst)

	_, users := m.snapshotStatsUsers()
	if users[0] != (UserCounter{ID: 1, Dir: "down", Bytes: 4000}) ||
		users[1] != (UserCounter{ID: 1, Dir: "up", Bytes: 1400}) {
		t.Fatalf("unexpected stats after poll 2: %+v", users)
	}

	// Poll 3: process restarted (`since` changed, counters reset to 300/600).
	fc.mu.Lock()
	fc.users[1].BytesFromClient = 300
	fc.users[1].BytesToClient = 600
	fc.users[1].Since = "2027-01-01T01:00:00Z"
	fc.mu.Unlock()
	m.drainTsubasaStats(inst)

	_, users = m.snapshotStatsUsers()
	if users[0] != (UserCounter{ID: 1, Dir: "down", Bytes: 4600}) ||
		users[1] != (UserCounter{ID: 1, Dir: "up", Bytes: 1700}) {
		t.Fatalf("unexpected stats after restart: %+v", users)
	}

	// Lite mode never returns Tsubasa stats.
	m.SetLiteMode(true)
	lite := m.Status("")
	if len(lite.StatsUsers) != 0 {
		t.Fatalf("lite mode must not expose StatsUsers: %+v", lite.StatsUsers)
	}
}

func TestTsubasaHotReloadAndRollback(t *testing.T) {
	baseDir := t.TempDir()
	m := NewManager(baseDir)
	runDir := m.runDir("tsubasa")
	sockPath := filepath.Join(runDir, "tsubasa-7.sock")
	peersPath := filepath.Join(runDir, "tsubasa-7-peers.toml")
	fc := startFakeTsubasaControl(t, sockPath, peersPath)

	oldPeers := "[default]\npassword = \"pw0\"\nips = [\"10.9.0.2\"]\n\n[u2]\npassword = \"pw2\"\nips = [\"10.9.0.4\"]\n"
	if err := os.WriteFile(peersPath, []byte(oldPeers), 0o600); err != nil {
		t.Fatal(err)
	}

	fakeProc := &process{running: true}
	procSpec := ProcessSpec{Name: "tsubasa-7", Args: []string{"-control", "unix:" + sockPath}}
	exitFile := File{Name: "tsubasa-7.toml", Content: "mode = \"server\"\n"}
	oldReq := ApplyRequest{
		Type:      "tsubasa",
		Enabled:   true,
		Hash:      "h1",
		Processes: []ProcessSpec{procSpec},
		Files: []File{
			exitFile,
			{Name: "tsubasa-7-peers.toml", Content: oldPeers},
		},
	}
	inst := &instance{
		req:   oldReq,
		bins:  map[string]string{"": "/usr/local/bin/tsubasa-tun"},
		procs: []*process{fakeProc},
		logs:  &logRing{},
	}
	m.instances["tsubasa"] = inst

	// Record a prior watermark for u2 so final bytes delta accurately.
	m.tsubasaWatermarks[sockPath+"\x00u2"] = tsubasaWatermark{since: "2027-01-01T00:00:00Z", up: 200, down: 500}
	fc.mu.Lock()
	fc.reloadResp = tsubasaReloadResponse{
		Added:   []string{"u3"},
		Removed: []string{"u2"},
		Final:   []tsubasaFinalStat{{Name: "u2", BytesFromClient: 550, BytesToClient: 1200}},
	}
	fc.mu.Unlock()

	newPeers := "[default]\npassword = \"pw0\"\nips = [\"10.9.0.2\"]\n\n[u3]\npassword = \"pw3\"\nips = [\"10.9.0.5\"]\n"
	newReq := oldReq
	newReq.Hash = "h2"
	newReq.Files = []File{exitFile, {Name: "tsubasa-7-peers.toml", Content: newPeers}}

	ok, err := m.tryTsubasaHotReload(inst, newReq, runDir, "/usr/local/bin/tsubasa-tun")
	if err != nil || !ok {
		t.Fatalf("tryTsubasaHotReload failed: ok=%v err=%v", ok, err)
	}
	if fc.reloadCalls != 1 || fc.lastPeers != newPeers {
		t.Fatalf("reload not called with new peers: calls=%d got=%q", fc.reloadCalls, fc.lastPeers)
	}
	if inst.procs[0] != fakeProc || inst.req.Hash != "h2" {
		t.Fatal("hot reload replaced process or did not update req hash")
	}
	_, users := m.snapshotStatsUsers()
	if len(users) != 2 ||
		users[0] != (UserCounter{ID: 2, Dir: "down", Bytes: 700}) ||
		users[1] != (UserCounter{ID: 2, Dir: "up", Bytes: 350}) {
		t.Fatalf("unexpected final stats delta: %+v", users)
	}

	// Reload failure must restore previous peers.toml and return ok=false.
	badPeers := "[broken"
	badReq := newReq
	badReq.Hash = "h3"
	badReq.Files = []File{exitFile, {Name: "tsubasa-7-peers.toml", Content: badPeers}}
	fc.mu.Lock()
	fc.reloadErr = "parse error"
	fc.mu.Unlock()

	ok, err = m.tryTsubasaHotReload(inst, badReq, runDir, "/usr/local/bin/tsubasa-tun")
	if ok || err == nil {
		t.Fatalf("expected rollback on reload failure, got ok=%v err=%v", ok, err)
	}
	restored, _ := os.ReadFile(peersPath)
	if string(restored) != newPeers {
		t.Fatalf("peers.toml not restored after reload error: got %q", restored)
	}
}
