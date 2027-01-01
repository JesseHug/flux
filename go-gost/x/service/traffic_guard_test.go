package service

import (
	"net"
	"testing"
	"time"
)

func TestTrafficGuardClosesAndRejectsForwardingConnections(t *testing.T) {
	defer SetTrafficPaused(false)
	c, peer := net.Pipe()
	defer peer.Close()
	if !forwarding.enter(&c) {
		t.Fatal("unexpected initial block")
	}
	defer forwarding.leave(&c)
	SetTrafficPaused(true)
	_ = peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := peer.Read(make([]byte, 1)); err == nil {
		t.Fatal("existing flow survived")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("flow not closed")
	}
	next, other := net.Pipe()
	defer next.Close()
	defer other.Close()
	if forwarding.enter(&next) {
		t.Fatal("allowed new connection")
	}
	SetTrafficPaused(false)
	if !forwarding.enter(&next) {
		t.Fatal("still blocked")
	}
	forwarding.leave(&next)
}
