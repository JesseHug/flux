package kernel

import (
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestTrafficGuardMuxCannotReopenOnRestore(t *testing.T) {
	dir := t.TempDir()
	cfg := MuxConfig{Enabled: true, Listen: "127.0.0.1", Port: freeLocalTCPPort(t), Routes: []MuxRoute{{SNI: "guard.example.com", Target: "127.0.0.1:8443"}}, Hash: "guard"}
	m := NewManager(dir)
	defer m.Shutdown()
	if st, err := m.ApplyMux(cfg); err != nil || !st.Running {
		t.Fatalf("initial mux: %+v %v", st, err)
	}
	m.SetTrafficPaused(true)
	if m.mux.state().Running {
		t.Fatal("mux still listening")
	}
	if st, err := m.ApplyMux(cfg); err != nil || st.Running {
		t.Fatalf("replay: %+v %v", st, err)
	}
	restored := NewManager(dir)
	defer restored.Shutdown()
	restored.SetTrafficPaused(true)
	restored.restoreMux()
	if restored.mux.state().Running {
		t.Fatal("mux reopened during restart")
	}
	restored.SetTrafficPaused(false)
	if st, err := restored.ApplyMux(cfg); err != nil || !st.Running {
		t.Fatalf("release: %+v %v", st, err)
	}
}

func TestTrafficGuardClosesActiveMuxRelay(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = io.Copy(c, c)
	}()
	m := NewManager(t.TempDir())
	defer m.Shutdown()
	cfg := MuxConfig{Enabled: true, Listen: "127.0.0.1", Port: freeLocalTCPPort(t), FallbackTarget: ln.Addr().String()}
	if _, err := m.ApplyMux(cfg); err != nil {
		t.Fatal(err)
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(cfg.Listen, strconv.Itoa(cfg.Port)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	const payload = "GET / HTTP/1.1\r\n"
	if _, err := io.WriteString(c, payload); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != payload {
		t.Fatalf("fallback not active: %v", err)
	}
	m.SetTrafficPaused(true)
	if _, err := c.Read(buf); err == nil {
		t.Fatal("mux kept forwarding")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("mux left the existing connection open")
	}
}
