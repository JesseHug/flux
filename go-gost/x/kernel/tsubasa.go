package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

type tsubasaWatermark struct {
	since string
	up    int64
	down  int64
}

type tsubasaUserStat struct {
	Name            string `json:"name"`
	Sessions        int    `json:"sessions"`
	Flows           int    `json:"flows"`
	BytesFromClient int64  `json:"bytes_from_client"`
	BytesToClient   int64  `json:"bytes_to_client"`
	Since           string `json:"since"`
}

type tsubasaFinalStat struct {
	Name            string `json:"name"`
	BytesFromClient int64  `json:"bytes_from_client"`
	BytesToClient   int64  `json:"bytes_to_client"`
}

type tsubasaReloadResponse struct {
	Added          []string           `json:"added"`
	Changed        []string           `json:"changed"`
	Removed        []string           `json:"removed"`
	SessionsClosed int                `json:"sessions_closed"`
	Final          []tsubasaFinalStat `json:"final"`
	Error          string             `json:"error"`
}

func parseTsubasaUserID(name string) (int64, bool) {
	if !strings.HasPrefix(name, "u") {
		return 0, false
	}
	id, err := strconv.ParseInt(name[1:], 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func tsubasaControlClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: statsQueryTimeout,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func tsubasaFetchUsers(ctx context.Context, sockPath string) ([]tsubasaUserStat, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/v1/users", nil)
	if err != nil {
		return nil, err
	}
	resp, err := tsubasaControlClient(sockPath).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var users []tsubasaUserStat
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&users); err != nil {
		return nil, err
	}
	return users, nil
}

func tsubasaReload(ctx context.Context, sockPath string) (tsubasaReloadResponse, error) {
	var out tsubasaReloadResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/reload", nil)
	if err != nil {
		return out, err
	}
	resp, err := tsubasaControlClient(sockPath).Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("解析 reload 响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := out.Error
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		return out, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	return out, nil
}

func (m *Manager) hasTsubasaStats() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst := m.instances["tsubasa"]; inst != nil && inst.req.Enabled {
		return true
	}
	return len(m.statsTotals) > 0
}

func (m *Manager) tsubasaSockets(inst *instance) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst == nil || inst.req.Type != "tsubasa" || len(inst.procs) == 0 {
		return nil
	}
	runDir := m.runDir("tsubasa")
	specs := inst.req.processSpecs()
	out := make([]string, 0, len(specs))
	for _, spec := range specs {
		out = append(out, filepath.Join(runDir, spec.Name+".sock"))
	}
	return out
}

func (m *Manager) drainTsubasaStats(inst *instance) {
	if m.IsLiteMode() || inst == nil {
		return
	}
	socks := m.tsubasaSockets(inst)
	if len(socks) == 0 {
		return
	}
	m.statsDrainMu.Lock()
	defer m.statsDrainMu.Unlock()
	for _, sock := range socks {
		ctx, cancel := context.WithTimeout(context.Background(), statsQueryTimeout)
		users, err := tsubasaFetchUsers(ctx, sock)
		cancel()
		if err != nil {
			continue
		}
		m.mu.Lock()
		changed := false
		for _, u := range users {
			id, ok := parseTsubasaUserID(u.Name)
			if !ok {
				continue
			}
			key := sock + "\x00" + u.Name
			prev, hasPrev := m.tsubasaWatermarks[key]
			var dUp, dDown int64
			if !hasPrev || (u.Since != "" && prev.since != "" && u.Since != prev.since) {
				dUp, dDown = u.BytesFromClient, u.BytesToClient
			} else {
				if u.BytesFromClient >= prev.up {
					dUp = u.BytesFromClient - prev.up
				} else {
					dUp = u.BytesFromClient
				}
				if u.BytesToClient >= prev.down {
					dDown = u.BytesToClient - prev.down
				} else {
					dDown = u.BytesToClient
				}
			}
			m.tsubasaWatermarks[key] = tsubasaWatermark{
				since: u.Since,
				up:    u.BytesFromClient,
				down:  u.BytesToClient,
			}
			if dUp > 0 {
				m.statsTotals[userCounterKey{id: id, dir: "up"}] += dUp
				changed = true
			}
			if dDown > 0 {
				m.statsTotals[userCounterKey{id: id, dir: "down"}] += dDown
				changed = true
			}
		}
		if changed {
			m.persistStatsLocked()
		}
		m.mu.Unlock()
	}
}

func (m *Manager) applyTsubasaFinalStats(sock string, finals []tsubasaFinalStat) {
	if len(finals) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	for _, f := range finals {
		id, ok := parseTsubasaUserID(f.Name)
		if !ok {
			continue
		}
		key := sock + "\x00" + f.Name
		prev, hasPrev := m.tsubasaWatermarks[key]
		dUp, dDown := f.BytesFromClient, f.BytesToClient
		if hasPrev {
			if f.BytesFromClient >= prev.up {
				dUp = f.BytesFromClient - prev.up
			}
			if f.BytesToClient >= prev.down {
				dDown = f.BytesToClient - prev.down
			}
		}
		delete(m.tsubasaWatermarks, key)
		if dUp > 0 {
			m.statsTotals[userCounterKey{id: id, dir: "up"}] += dUp
			changed = true
		}
		if dDown > 0 {
			m.statsTotals[userCounterKey{id: id, dir: "down"}] += dDown
			changed = true
		}
	}
	if changed {
		m.persistStatsLocked()
	}
}

// tryTsubasaHotReload updates changed *-peers.toml files and calls POST /v1/reload
// on the corresponding Unix sockets so unchanged peers never drop connections.
// Returns (true, nil) when handled in place; (false, err) when a caller should
// fall back to restarting the process.
func (m *Manager) tryTsubasaHotReload(inst *instance, req ApplyRequest, runDir, mainBin string) (bool, error) {
	if req.Type != "tsubasa" || !req.Enabled || m.trafficPaused {
		return false, nil
	}
	m.mu.Lock()
	running := len(inst.procs) > 0
	for _, p := range inst.procs {
		if r, _, _, _, _ := p.snapshot(); !r {
			running = false
		}
	}
	sameBin := inst.bins[""] == mainBin
	sameProcs := reflect.DeepEqual(inst.req.processSpecs(), req.processSpecs())
	samePorts := reflect.DeepEqual(inst.req.Ports, req.Ports)
	prevReqFiles := inst.req.Files
	m.mu.Unlock()
	if !running || !sameBin || !sameProcs || !samePorts || len(prevReqFiles) != len(req.Files) {
		return false, nil
	}

	prevByName := make(map[string]string, len(prevReqFiles))
	for _, f := range prevReqFiles {
		prevByName[f.Name] = f.Content
	}
	var changedPeers []File
	for _, f := range req.Files {
		old, ok := prevByName[f.Name]
		if !ok {
			return false, nil
		}
		if old == f.Content {
			continue
		}
		if !strings.HasSuffix(f.Name, "-peers.toml") {
			return false, nil
		}
		changedPeers = append(changedPeers, f)
	}
	if len(changedPeers) == 0 {
		return false, nil
	}

	backups := make(map[string][]byte, len(changedPeers))
	restore := func() {
		for path, data := range backups {
			if data != nil {
				_ = writeFileAtomic(path, data, 0o600)
			}
		}
	}
	var socks []string
	for _, f := range changedPeers {
		path := filepath.Join(runDir, f.Name)
		oldData, err := os.ReadFile(path)
		if err != nil {
			backups[path] = nil
		} else {
			backups[path] = oldData
		}
		if err := writeFileAtomic(path, []byte(f.Content), 0o600); err != nil {
			restore()
			return false, err
		}
		base := strings.TrimSuffix(f.Name, "-peers.toml")
		socks = append(socks, filepath.Join(runDir, base+".sock"))
	}

	m.statsDrainMu.Lock()
	defer m.statsDrainMu.Unlock()
	for _, sock := range socks {
		ctx, cancel := context.WithTimeout(context.Background(), statsQueryTimeout)
		res, err := tsubasaReload(ctx, sock)
		cancel()
		if err != nil {
			restore()
			return false, fmt.Errorf("tsubasa 热重载失败 (%s): %w", filepath.Base(sock), err)
		}
		m.applyTsubasaFinalStats(sock, res.Final)
	}

	m.mu.Lock()
	inst.req = req
	inst.err = ""
	m.mu.Unlock()
	m.persist()
	return true, nil
}
