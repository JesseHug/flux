package handler

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"go-backend/internal/store/model"
)

func shouldPauseTraffic(n model.Node, usage nodeTraffic) bool {
	return n.TrafficGuard && n.TrafficQuotaGB > 0 && model.TrafficUsed(n.TrafficCalc, usage.Up, usage.Down) >= n.TrafficQuotaGB<<30
}

func (h *Handler) runTrafficGuards(ctx context.Context) {
	defer h.jobsWG.Done()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		if err := h.checkTrafficGuards(ctx); err != nil {
			log.Printf("traffic guard: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Reuse the grouped queries used by the node list. Only transitions and
// unacknowledged commands need another check under the per-node lock.
func (h *Handler) checkTrafficGuards(ctx context.Context) error {
	nodes, err := h.repo.ListTrafficGuardNodes()
	if err != nil || len(nodes) == 0 {
		return err
	}
	usage, err := h.periodTraffic(nodes, time.Now())
	if err != nil {
		return err
	}
	for _, n := range nodes {
		if ctx.Err() != nil {
			return nil
		}
		if shouldPauseTraffic(n, usage[n.ID]) == n.TrafficPaused && n.TrafficGuardError == "" {
			continue
		}
		if n.TrafficGuardError != "" && !h.wsServer.IsNodeOnline(n.ID) {
			continue
		}
		if err := h.syncTrafficGuard(n.ID, false); err != nil && n.TrafficGuardError == "" {
			log.Printf("traffic guard node=%d: %v", n.ID, err)
		}
	}
	return nil
}

func (h *Handler) syncTrafficGuard(id int64, reconnect bool) error {
	v, _ := h.trafficGuardLocks.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	n, err := h.repo.GetNodeByID(id)
	if err != nil || n == nil {
		return err
	}
	mode := defaultNodeForwardMode(n.ForwardMode)
	if n.IsRemote != 0 || mode == "nftables" || mode == "lite" || (!n.TrafficGuard && !n.TrafficPaused && n.TrafficGuardError == "") {
		return nil
	}
	usage, err := h.periodTraffic([]model.Node{*n}, time.Now())
	if err != nil {
		return err
	}
	paused := shouldPauseTraffic(*n, usage[id])
	if !reconnect && paused == n.TrafficPaused && n.TrafficGuardError == "" {
		return nil
	}
	err = h.applyTrafficGuard(*n, paused, func() error {
		_, err := h.wsServer.SendCommand(id, "SetTrafficPause", map[string]any{"paused": paused}, 10*time.Second)
		return err
	})
	if err == nil && !paused && !reconnect {
		// Rebuild from the panel's current desired state, never start every kernel.
		go h.reconcileNodeKernels(id)
	}
	return err
}

// The acknowledged state is independent of the switch. Persist a pending
// command before sending: after a timeout or crash the next check can also
// undo a pause that succeeded on the agent without returning a response.
func (h *Handler) applyTrafficGuard(n model.Node, paused bool, send func() error) error {
	if n.TrafficGuardError == "" {
		if err := h.repo.UpdateNodeColumns(n.ID, map[string]any{"traffic_guard_error": "等待 Agent 确认"}); err != nil {
			return err
		}
	}
	if err := send(); err != nil {
		msg := truncate(err.Error(), 240)
		if msg != n.TrafficGuardError {
			if dbErr := h.repo.UpdateNodeColumns(n.ID, map[string]any{"traffic_guard_error": msg}); dbErr != nil {
				return dbErr
			}
			h.notifyForNode(n.ID, notifyEventTrafficGuard, "服务器流量保护待同步", fmt.Sprintf("服务器：%s\n%s", n.Name, msg))
		}
		return err
	}
	if err := h.repo.UpdateNodeColumns(n.ID, map[string]any{"traffic_guard_error": "", "traffic_paused": paused}); err != nil {
		return err
	}
	if paused != n.TrafficPaused {
		title := "服务器流量保护已解除"
		if paused {
			title = "服务器流量超额，已暂停服务"
		}
		h.notifyForNode(n.ID, notifyEventTrafficGuard, title, fmt.Sprintf("服务器：%s\n每月额度：%d GB", n.Name, n.TrafficQuotaGB))
	}
	return nil
}
