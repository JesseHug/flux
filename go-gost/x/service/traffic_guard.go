package service

import (
	"net"
	"sync"
)

// Track accepted connections, including those still draining after a rule
// replacement. The agent's control socket is not a forwarding connection.
type trafficGate struct {
	mu     sync.Mutex
	paused bool
	active map[*net.Conn]struct{}
}

var forwarding = trafficGate{active: make(map[*net.Conn]struct{})}

func (g *trafficGate) enter(conn *net.Conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paused {
		return false
	}
	g.active[conn] = struct{}{}
	return true
}

func (g *trafficGate) leave(conn *net.Conn) {
	g.mu.Lock()
	delete(g.active, conn)
	g.mu.Unlock()
}

func TrafficPaused() bool {
	forwarding.mu.Lock()
	defer forwarding.mu.Unlock()
	return forwarding.paused
}

// SetTrafficPaused preserves each rule's own enabled/paused setting.
func SetTrafficPaused(paused bool) {
	g := &forwarding
	g.mu.Lock()
	g.paused = paused
	var closing []net.Conn
	if paused {
		for c := range g.active {
			closing = append(closing, *c)
		}
	}
	g.mu.Unlock()
	for _, c := range closing {
		_ = c.Close()
	}
}
