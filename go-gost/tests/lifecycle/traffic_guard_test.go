//go:build linux || darwin

package lifecycle_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Use the installed binary name so all agent state, including the pause
// marker, lives under this test's isolated data directory.
func TestTrafficGuardSurvivesAgentRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the agent binary")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "flux-agent")
	if out, err := exec.Command("go", "build", "-o", binary, "../..").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, e := echo.Accept()
			if e != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	sockets := make(chan *websocket.Conn, 2)
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/system-info" {
			w.WriteHeader(200)
			return
		}
		_, markerErr := os.Stat(filepath.Join(dir, ".traffic-paused"))
		if got, want := r.URL.Query().Get("trafficPaused") == "1", markerErr == nil; got != want {
			t.Errorf("reported pause %v, want %v", got, want)
		}
		up := websocket.Upgrader{}
		if c, err := up.Upgrade(w, r, nil); err == nil {
			sockets <- c
		}
	}))
	defer panel.Close()
	writeJSON(t, filepath.Join(dir, "config.json"), map[string]any{"addr": panel.URL, "secret": "audit-secret"})
	addr := address(t)
	cfg := service("71_1_0", addr)
	cfg["handler"] = map[string]any{"type": "tcp"}
	cfg["forwarder"] = map[string]any{"nodes": []any{map[string]any{"name": "echo", "addr": echo.Addr().String()}}}
	writeJSON(t, filepath.Join(dir, "gost.json"), map[string]any{"services": []any{cfg}})
	start := func() (*websocket.Conn, func()) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, binary, "-C", "gost.json")
		cmd.Dir = dir
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		select {
		case c := <-sockets:
			return c, func() { cancel(); _ = cmd.Wait(); _ = c.Close() }
		case <-time.After(8 * time.Second):
			cancel()
			_ = cmd.Wait()
			t.Fatal("agent did not connect")
			return nil, nil
		}
	}
	toggle := func(c *websocket.Conn, paused bool) {
		t.Helper()
		if err := c.WriteJSON(map[string]any{"type": "SetTrafficPause", "requestId": "guard", "data": map[string]bool{"paused": paused}}); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			_, b, err := c.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			res := decodeResponse(t, b)
			if res["requestId"] == "guard" {
				if res["success"] != true {
					t.Fatalf("guard failed: %v", res)
				}
				return
			}
		}
	}
	dial := func() net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	roundtrip := func(c net.Conn) bool {
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Write([]byte("ping")); err != nil {
			return false
		}
		b := make([]byte, 4)
		_, err := io.ReadFull(c, b)
		return err == nil && string(b) == "ping"
	}
	func() {
		ws, stop := start()
		defer stop()
		first := dial()
		defer first.Close()
		if !roundtrip(first) {
			t.Fatal("initial forward failed")
		}
		toggle(ws, true)
		if roundtrip(first) {
			t.Fatal("old flow survived guard")
		}
	}()
	ws, stop := start()
	defer stop()
	blocked := dial()
	defer blocked.Close()
	if roundtrip(blocked) {
		t.Fatal("guard lost after restart")
	}
	toggle(ws, false)
	resumed := dial()
	defer resumed.Close()
	if !roundtrip(resumed) {
		t.Fatal("forward did not recover")
	}
}
