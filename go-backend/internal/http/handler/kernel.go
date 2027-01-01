package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go-backend/internal/http/middleware"
	"go-backend/internal/http/response"
	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

const (
	singboxNTPModeConfigKey   = "singbox_ntp_mode"
	singboxCacheFileConfigKey = "singbox_cache_file"
)

const (
	kernelApplyTimeout        = 5 * time.Minute
	kernelAutoDownloadTimeout = 45 * time.Second
	kernelCommandTimeout      = 20 * time.Second
	kernelReleaseFetchTimeout = 5 * time.Second
	kernelReleaseFailTTL      = 3 * time.Minute
	maxConcurrentKernelPushes = 8

	kernelStatusPending = "pending"
	kernelStatusRunning = "running"
	kernelStatusStopped = "stopped"
	kernelStatusError   = "error"
	// kernelStatusOffline is shown, never stored: the node is offline, so
	// the last known state may be stale (e.g. the server was reinstalled).
	kernelStatusOffline = "offline"
)

// kernelStatusOnNode is the status to show for a kernel: what the agent
// last reported, unless the node is offline and the report is out of date.
func kernelStatusOnNode(status string, node *model.Node) string {
	// Imported nodes have no kernel (and no status) to override.
	if status == "" || status == kernelStatusPending {
		return status
	}
	if node == nil || node.Status != 1 {
		return kernelStatusOffline
	}
	return status
}

var kernelStatusInterval = 60 * time.Second

// kernelApplyLocks serializes renders and dispatches per kernel so two edits
// in quick succession cannot reach the agent out of order.
var kernelApplyLocks sync.Map

func lockKernelApply(kernelID int64) func() {
	v, _ := kernelApplyLocks.LoadOrStore(kernelID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

type kernelView struct {
	ID               int64  `json:"id"`
	NodeID           int64  `json:"nodeId"`
	NodeName         string `json:"nodeName"`
	NodeOnline       bool   `json:"nodeOnline"`
	KernelType       string `json:"kernelType"`
	Version          string `json:"version"`
	InstalledVersion string `json:"installedVersion"`
	Status           string `json:"status"`
	LastError        string `json:"lastError"`
	Synced           bool   `json:"synced"`
	Enabled          bool   `json:"enabled"`
	InboundCount     int    `json:"inboundCount"`
	UpdatedTime      int64  `json:"updatedTime"`
}

type inboundView struct {
	ID           int64  `json:"id"`
	KernelID     int64  `json:"kernelId"`
	KernelType   string `json:"kernelType"`
	KernelStatus string `json:"kernelStatus"`
	External     bool   `json:"external"`
	// ImportedSummary / ImportedParams describe imported nodes, whose
	// parameters live in the stored proxy rather than the kernel fields.
	ImportedSummary  string             `json:"importedSummary,omitempty"`
	ImportedParams   [][2]string        `json:"importedParams,omitempty"`
	NodeID           int64              `json:"nodeId"`
	NodeName         string             `json:"nodeName"`
	NodeServerIP     string             `json:"nodeServerIp"`
	Name             string             `json:"name"`
	Protocol         string             `json:"protocol"`
	Listen           string             `json:"listen"`
	Port             int                `json:"port"`
	Network          string             `json:"network"`
	Settings         kernel.Settings    `json:"settings"`
	Transport        kernel.Transport   `json:"transport"`
	Security         kernelSecurityView `json:"security"`
	Extra            string             `json:"extra"`
	ShareAddressMode string             `json:"shareAddressMode"`
	ShareAddress     string             `json:"shareAddress"`
	ShareHost        string             `json:"shareHost"`
	SharePort        int                `json:"sharePort"`
	MuxPort          int                `json:"muxPort,omitempty"`
	Remark           string             `json:"remark"`
	RelayOnly        bool               `json:"relayOnly"`
	RelayCount       int                `json:"relayCount"`
	AcceptProxy      bool               `json:"acceptProxyProtocol"`
	Whitelist        bool               `json:"relayWhitelist"`
	WhitelistExtra   string             `json:"whitelistExtra"`
	Enabled          bool               `json:"enabled"`
	UploadBytes      int64              `json:"uploadBytes"`
	DownloadBytes    int64              `json:"downloadBytes"`
	CreatedTime      int64              `json:"createdTime"`
	UpdatedTime      int64              `json:"updatedTime"`
	// Probe is the last reachability check made from the panel server.
	Probe *reachProbe `json:"probe,omitempty"`
	// SourceID / SourceName: the remote subscription it came from.
	SourceID   int64  `json:"sourceId,omitempty"`
	SourceName string `json:"sourceName,omitempty"`
	// OutboundID is the inbound this one's traffic is chained through (0 =
	// direct); OutboundMissing flags a target that was deleted.
	OutboundID      int64  `json:"outboundId"`
	OutboundName    string `json:"outboundName,omitempty"`
	OutboundMissing bool   `json:"outboundMissing,omitempty"`
	// DialerProxyInboundID chains this landing node through a concrete relay inbound.
	DialerProxyInboundID   int64  `json:"dialerProxyInboundId"`
	DialerProxyInboundName string `json:"dialerProxyInboundName,omitempty"`
	// SplitRules are the inbound's 分流 rules.
	SplitRules []kernel.SplitRule `json:"splitRules"`
	// DefaultBlock: what no 分流 rule matched is dropped.
	DefaultBlock bool `json:"defaultBlock"`
	// RateUpMbps / RateDownMbps: the inbound's speed limits, 0 = none.
	RateUpMbps         int               `json:"rateUpMbps"`
	RateDownMbps       int               `json:"rateDownMbps"`
	OutboundBindIP     string            `json:"outboundBindIp"`
	OutboundIPStrategy string            `json:"outboundIpStrategy"`
	Tags               []string          `json:"tags"`
	CDN                *kernel.CDNConfig `json:"cdn,omitempty"`
}

// kernelSecurityView hides the self-signed private material and DNS API
// credentials from list output; saving without them keeps the stored ones.
type kernelSecurityView struct {
	kernel.Security
	CertPEM       string `json:"certPem,omitempty"`
	KeyPEM        string `json:"keyPem,omitempty"`
	CertPEMSet    bool   `json:"certPemSet,omitempty"`
	ECHServerKeys string `json:"echServerKeys,omitempty"`
	ECHKeysSet    bool   `json:"echKeysSet,omitempty"`
	ACMEDNSKey    string `json:"acmeDnsKey,omitempty"`
	ACMEDNSSecret string `json:"acmeDnsSecret,omitempty"`
	ACMEDNSSet    bool   `json:"acmeDnsSet,omitempty"`
}

// inboundSecurityRequest accepts list output's acmeDnsSet flag when clients
// round-trip an item from /inbound/list back into /inbound/update.
type inboundSecurityRequest struct {
	kernel.Security
	CertPEMSet bool `json:"certPemSet,omitempty"`
	ECHKeysSet bool `json:"echKeysSet,omitempty"`
	ACMEDNSSet bool `json:"acmeDnsSet,omitempty"`
}

type inboundRequest struct {
	OutboundBindIP       *string                 `json:"outboundBindIp"`
	OutboundIPStrategy   *string                 `json:"outboundIpStrategy"`
	ID                   int64                   `json:"id"`
	NodeID               int64                   `json:"nodeId"`
	KernelType           string                  `json:"kernelType"`
	Name                 *string                 `json:"name"`
	Protocol             *string                 `json:"protocol"`
	Listen               *string                 `json:"listen"`
	Port                 *int                    `json:"port"`
	Settings             *kernel.Settings        `json:"settings"`
	Transport            *kernel.Transport       `json:"transport"`
	Security             *inboundSecurityRequest `json:"security"`
	Extra                *string                 `json:"extra"`
	ShareAddressMode     *string                 `json:"shareAddressMode"`
	ShareHost            *string                 `json:"shareHost"`
	SharePort            *int                    `json:"sharePort"`
	Remark               *string                 `json:"remark"`
	RelayOnly            *bool                   `json:"relayOnly"`
	AcceptProxyProtocol  *bool                   `json:"acceptProxyProtocol"`
	RelayWhitelist       *bool                   `json:"relayWhitelist"`
	WhitelistExtra       *string                 `json:"whitelistExtra"`
	OutboundID           *int64                  `json:"outboundId"`
	DialerProxyInboundID *int64                  `json:"dialerProxyInboundId"`
	SplitRules           *[]kernel.SplitRule     `json:"splitRules"`
	DefaultBlock         *bool                   `json:"defaultBlock"`
	RateUpMbps           *int                    `json:"rateUpMbps"`
	RateDownMbps         *int                    `json:"rateDownMbps"`
	Enabled              *bool                   `json:"enabled"`
	Tags                 *[]string               `json:"tags,omitempty"`
	CDN                  *kernel.CDNConfig       `json:"cdn,omitempty"`
	DryRun               bool                    `json:"dryRun,omitempty"`

	// Read-only /inbound/list view fields ignored on save so full items round-trip safely.
	KernelID               int64           `json:"kernelId,omitempty"`
	KernelStatus           string          `json:"kernelStatus,omitempty"`
	External               bool            `json:"external,omitempty"`
	ImportedSummary        string          `json:"importedSummary,omitempty"`
	ImportedParams         [][2]string     `json:"importedParams,omitempty"`
	NodeName               string          `json:"nodeName,omitempty"`
	NodeServerIP           string          `json:"nodeServerIp,omitempty"`
	Network                string          `json:"network,omitempty"`
	ShareAddress           string          `json:"shareAddress,omitempty"`
	MuxPort                int             `json:"muxPort,omitempty"`
	RelayCount             int             `json:"relayCount,omitempty"`
	UploadBytes            int64           `json:"uploadBytes,omitempty"`
	DownloadBytes          int64           `json:"downloadBytes,omitempty"`
	CreatedTime            int64           `json:"createdTime,omitempty"`
	UpdatedTime            int64           `json:"updatedTime,omitempty"`
	Probe                  json.RawMessage `json:"probe,omitempty"`
	SourceID               int64           `json:"sourceId,omitempty"`
	SourceName             string          `json:"sourceName,omitempty"`
	OutboundName           string          `json:"outboundName,omitempty"`
	OutboundMissing        bool            `json:"outboundMissing,omitempty"`
	DialerProxyInboundName string          `json:"dialerProxyInboundName,omitempty"`
}

// ---- conversion ----

func inboundFromModel(row model.NodeInbound) (kernel.Inbound, error) {
	in := kernel.Inbound{ID: row.ID, Protocol: row.Protocol, Listen: row.Listen, Port: row.Port,
		AcceptProxyProtocol: row.AcceptProxyProtocol == 1, OutboundBindIP: row.OutboundBindIP, OutboundIPStrategy: row.OutboundIPStrategy}
	if err := unmarshalOptional(row.Settings, &in.Settings); err != nil {
		return in, fmt.Errorf("入站 %d settings 损坏: %v", row.ID, err)
	}
	if err := unmarshalOptional(row.Transport, &in.Transport); err != nil {
		return in, fmt.Errorf("入站 %d transport 损坏: %v", row.ID, err)
	}
	if err := unmarshalOptional(row.Security, &in.Security); err != nil {
		return in, fmt.Errorf("入站 %d security 损坏: %v", row.ID, err)
	}
	if strings.TrimSpace(row.Extra) != "" {
		in.Extra = json.RawMessage(row.Extra)
	}
	return in, nil
}

func unmarshalOptional(raw string, out interface{}) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return json.Unmarshal([]byte(raw), out)
}

func rowCDNConfig(row model.NodeInbound) *kernel.CDNConfig {
	raw := strings.TrimSpace(row.CDNConfig)
	if raw == "" {
		return nil
	}
	var cfg kernel.CDNConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil
	}
	return &cfg
}

func encodeCDNConfig(cfg *kernel.CDNConfig) string {
	if cfg == nil || !cfg.Enabled {
		return ""
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	return string(b)
}

func applyInboundToModel(in kernel.Inbound, row *model.NodeInbound) error {
	settings, err := json.Marshal(in.Settings)
	if err != nil {
		return err
	}
	transport, err := json.Marshal(in.Transport)
	if err != nil {
		return err
	}
	security, err := json.Marshal(in.Security)
	if err != nil {
		return err
	}
	row.Protocol = in.Protocol
	row.Listen = in.Listen
	row.Port = in.Port
	row.Settings = string(settings)
	row.Transport = string(transport)
	row.Security = string(security)
	row.Extra = string(in.Extra)
	row.OutboundBindIP = in.OutboundBindIP
	row.OutboundIPStrategy = in.OutboundIPStrategy
	return nil
}

// ---- kernel endpoints ----

func (h *Handler) kernelCapabilities(w http.ResponseWriter, r *http.Request) {
	response.WriteJSON(w, response.OK(map[string]interface{}{
		"kernels":   kernel.Catalog(),
		"ssMethods": kernel.SSMethods(),
		"defaults": map[string]interface{}{
			"realitySni":                kernel.DefaultRealitySNI,
			"realityRecommendedDomains": kernel.RealityRecommendedDomains,
			"fingerprint":               kernel.DefaultFingerprint,
			"ssMethod":                  kernel.DefaultSSMethod,
			"flow":                      kernel.FlowVision,
		},
		"splitCategories": kernel.SplitCategories,
	}))
}

func (h *Handler) kernelList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		NodeID int64 `json:"nodeId"`
	}
	_ = decodeJSON(r.Body, &req)

	views, err := h.kernelViews(req.NodeID)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	response.WriteJSON(w, response.OK(views))
}

func (h *Handler) kernelViews(nodeID int64) ([]kernelView, error) {
	kernels, err := h.repo.ListNodeKernels(nodeID)
	if err != nil {
		return nil, err
	}
	inbounds, err := h.repo.ListNodeInbounds()
	if err != nil {
		return nil, err
	}
	counts := make(map[int64]int)
	for _, in := range inbounds {
		counts[in.KernelID]++
	}
	nodes := make(map[int64]*model.Node)
	views := make([]kernelView, 0, len(kernels))
	for _, k := range kernels {
		node, ok := nodes[k.NodeID]
		if !ok {
			node, _ = h.repo.GetNodeByID(k.NodeID)
			nodes[k.NodeID] = node
		}
		v := kernelView{
			ID:               k.ID,
			NodeID:           k.NodeID,
			KernelType:       k.KernelType,
			Version:          k.Version,
			InstalledVersion: k.InstalledVersion,
			Status:           kernelStatusOnNode(k.Status, node),
			LastError:        k.LastError,
			Synced:           k.ConfigHash != "" && k.ConfigHash == k.AppliedHash,
			Enabled:          k.Enabled == 1,
			InboundCount:     counts[k.ID],
			UpdatedTime:      k.UpdatedTime,
		}
		if node != nil {
			v.NodeName = node.Name
			v.NodeOnline = node.Status == 1
		}
		views = append(views, v)
	}
	return views, nil
}

func (h *Handler) kernelNodeEligible(nodeID int64) (*model.Node, error) {
	node, err := h.repo.GetNodeByID(nodeID)
	if err != nil {
		return nil, err
	}
	if node == nil {
		return nil, errors.New("服务器不存在")
	}
	if node.IsRemote == 1 {
		return nil, errors.New("远程服务器不支持部署内核")
	}
	if isNftablesForwardMode(node.ForwardMode) {
		return nil, errors.New("nftables 模式服务器不支持部署内核")
	}
	return node, nil
}

func (h *Handler) kernelInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		NodeID     int64  `json:"nodeId"`
		KernelType string `json:"kernelType"`
		Version    string `json:"version"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	node, err := h.kernelNodeEligible(req.NodeID)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	info, ok := kernel.Lookup(req.KernelType)
	if !ok || !info.Implemented || info.Relay {
		response.WriteJSON(w, response.ErrDefault("暂不支持该内核"))
		return
	}
	if info.Type == kernel.TypeTsubasa {
		if err := validateTsubasaNode(node); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	version := normalizeKernelVersion(req.Version)
	if version == "" {
		response.WriteJSON(w, response.ErrDefault("版本号格式错误"))
		return
	}
	// Kernels with a closed version list (Snell) store the concrete version
	// so the binary directory and protocol checks agree with what is pinned.
	resolved, err := kernel.ResolveVersion(info, version)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if len(info.Versions) > 0 {
		version = resolved
	} else if info.Type == kernel.TypeSingbox && version == "latest" {
		// The agent caches binaries by version. Send the release version so a
		// previous install in the "latest" directory cannot mask an upgrade.
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		tag, err := githubLatestTagAPI(ctx, info.ReleaseRepo, strings.TrimSpace(os.Getenv("GITHUB_TOKEN")))
		cancel()
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("查询 sing-box 最新版本失败: %v", err)))
			return
		}
		version = normalizeKernelVersion(tag)
		if version == "" || version == "latest" {
			response.WriteJSON(w, response.ErrDefault("sing-box 最新版本标签无效"))
			return
		}
	}

	now := time.Now().UnixMilli()
	k, err := h.repo.GetNodeKernelByType(req.NodeID, info.Type)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	if k != nil && (info.Type == kernel.TypeSnell || info.Type == kernel.TypeSingbox) {
		if err := h.checkKernelVersionFits(k.ID, info.Type, version); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	if k == nil {
		k = &model.NodeKernel{
			NodeID:      req.NodeID,
			KernelType:  info.Type,
			Version:     version,
			Status:      kernelStatusPending,
			Enabled:     1,
			CreatedTime: now,
			UpdatedTime: now,
		}
		if err := h.repo.CreateNodeKernel(k); err != nil {
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
	} else if err := h.repo.UpdateNodeKernelFields(k.ID, map[string]interface{}{
		"version": version, "enabled": 1, "updated_time": now,
	}); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}

	if err := h.applyKernel(k.ID, true); err != nil {
		response.WriteJSON(w, response.ErrDefault("内核已登记，但下发失败: "+err.Error()))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// normalizeKernelVersion accepts "latest" or a dotted version, returning ""
// for anything that could inject into a download URL.
func normalizeKernelVersion(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" || strings.EqualFold(v, "latest") {
		return "latest"
	}
	for _, c := range v {
		if !(c >= '0' && c <= '9') && c != '.' && c != '-' && !(c >= 'a' && c <= 'z') {
			return ""
		}
	}
	if len(v) > 40 {
		return ""
	}
	return v
}

func (h *Handler) kernelControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		ID     int64  `json:"id"`
		Action string `json:"action"`
		Force  bool   `json:"force"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	k, err := h.repo.GetNodeKernel(req.ID)
	if err != nil || k == nil {
		response.WriteJSON(w, response.ErrDefault("内核不存在"))
		return
	}
	now := time.Now().UnixMilli()

	switch req.Action {
	case "start", "stop":
		enabled := 0
		if req.Action == "start" {
			enabled = 1
		}
		if err := h.repo.UpdateNodeKernelFields(k.ID, map[string]interface{}{"enabled": enabled, "updated_time": now}); err != nil {
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
		if err := h.applyKernel(k.ID, false); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		_ = h.syncNodePortMuxIfEnabled(k.NodeID)
	case "restart":
		unlock := lockKernelApply(k.ID)
		_, err := h.sendNodeCommandWithTimeout(k.NodeID, "KernelControl", map[string]interface{}{
			"type": k.KernelType, "action": "restart",
		}, kernelCommandTimeout, false, false)
		unlock()
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		h.refreshNodeKernelStatus(k.NodeID)
	case "remove":
		if middleware.IsAPITokenRequest(r) {
			response.WriteJSON(w, response.Err(403, "该高危操作禁止使用 API 令牌，请登录网页后台执行"))
			return
		}
		unlock := lockKernelApply(k.ID)
		_, err := h.sendNodeCommandWithTimeout(k.NodeID, "KernelControl", map[string]interface{}{
			"type": k.KernelType, "action": "remove",
		}, kernelCommandTimeout, false, true)
		if err != nil && !req.Force {
			unlock()
			response.WriteJSON(w, response.ErrDefault("服务器卸载失败: "+err.Error()+"（可强制删除面板记录）"))
			return
		}
		var deletedNames []string
		var deletedIDs []int64
		if rows, lerr := h.repo.ListNodeInboundsByKernel(k.ID); lerr == nil {
			deletedNames, deletedIDs = h.collectInboundDeletedRefs(rows...)
			for _, row := range rows {
				h.removeInboundRelays(row.ID)
			}
		}
		err = h.repo.DeleteNodeKernel(k.ID)
		unlock()
		if err != nil {
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
		h.pruneSubscriptionDeletedRefs(deletedNames, deletedIDs)
		_ = h.syncNodePortMuxIfEnabled(k.NodeID)
	default:
		response.WriteJSON(w, response.ErrDefault("未知操作"))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) kernelLogs(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	k, err := h.repo.GetNodeKernel(id)
	if err != nil || k == nil {
		response.WriteJSON(w, response.ErrDefault("内核不存在"))
		return
	}
	res, err := h.sendNodeCommandWithTimeout(k.NodeID, "KernelStatus", map[string]interface{}{
		"logs": k.KernelType,
	}, kernelCommandTimeout, false, false)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	var status agentKernelStatus
	if err := remarshal(res.Data, &status); err != nil {
		response.WriteJSON(w, response.ErrDefault("服务器返回数据格式错误"))
		return
	}
	for _, ks := range status.Kernels {
		if ks.Type == k.KernelType {
			response.WriteJSON(w, response.OK(ks))
			return
		}
	}
	response.WriteJSON(w, response.OK(agentKernelState{Type: k.KernelType}))
}

// ---- inbound endpoints ----

func (h *Handler) inboundList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	rows, err := h.repo.ListNodeInbounds()
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	kernels, err := h.repo.ListNodeKernels(0)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	relays, err := h.repo.ListInboundRelays(0)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	relayCounts := make(map[int64]int)
	for _, rel := range relays {
		relayCounts[rel.InboundID]++
	}
	kernelByID := make(map[int64]model.NodeKernel, len(kernels))
	for _, k := range kernels {
		kernelByID[k.ID] = k
	}
	nodes := make(map[int64]*model.Node)
	sourceNames := map[int64]string{}
	if sources, err := h.repo.ListRemoteSources(); err == nil {
		for _, s := range sources {
			sourceNames[s.ID] = s.Name
		}
	}
	names := make(map[int64]string, len(rows))
	for _, row := range rows {
		names[row.ID] = row.Name
	}
	views := make([]inboundView, 0, len(rows))
	for _, row := range rows {
		in, err := inboundFromModel(row)
		if err != nil {
			log.Printf("kernel: %v", err)
		}
		node, ok := nodes[row.NodeID]
		if !ok {
			node, _ = h.repo.GetNodeByID(row.NodeID)
			nodes[row.NodeID] = node
		}
		k := kernelByID[row.KernelID]
		v := inboundView{
			ID:                 row.ID,
			KernelID:           row.KernelID,
			KernelType:         k.KernelType,
			KernelStatus:       kernelStatusOnNode(k.Status, node),
			External:           isExternalInbound(&row),
			NodeID:             row.NodeID,
			Name:               row.Name,
			Protocol:           row.Protocol,
			Listen:             row.Listen,
			Port:               row.Port,
			Network:            in.NetworkOn(k.KernelType),
			Settings:           in.Settings,
			Transport:          in.Transport,
			Security:           kernelSecurityView{Security: in.Security, CertPEMSet: in.Security.CertPEM != "" && in.Security.KeyPEM != "", ECHKeysSet: in.Security.ECHServerKeys != "", ACMEDNSSet: in.Security.ACMEDNSKey != ""},
			Extra:              row.Extra,
			ShareHost:          row.ShareHost,
			ShareAddressMode:   inboundShareMode(&row),
			SharePort:          row.SharePort,
			MuxPort:            row.MuxPort,
			Remark:             row.Remark,
			RelayOnly:          row.RelayOnly == 1,
			RelayCount:         relayCounts[row.ID],
			AcceptProxy:        row.AcceptProxyProtocol == 1,
			Whitelist:          row.RelayWhitelist == 1,
			WhitelistExtra:     row.WhitelistExtra,
			Enabled:            row.Enabled == 1,
			UploadBytes:        row.UploadBytes,
			DownloadBytes:      row.DownloadBytes,
			CreatedTime:        row.CreatedTime,
			UpdatedTime:        row.UpdatedTime,
			SourceID:           row.SourceID,
			SourceName:         sourceNames[row.SourceID],
			OutboundID:         row.OutboundID,
			SplitRules:         rowSplitRules(row),
			DefaultBlock:       row.DefaultBlock == 1,
			RateUpMbps:         row.RateUpMbps,
			RateDownMbps:       row.RateDownMbps,
			OutboundBindIP:     row.OutboundBindIP,
			OutboundIPStrategy: row.OutboundIPStrategy,
			Tags:               splitTags(row.Tags),
			CDN:                rowCDNConfig(row),
		}
		v.ShareAddress = inboundShareAddress(&row, nodes[row.NodeID])
		if v.SplitRules == nil {
			v.SplitRules = []kernel.SplitRule{}
		}
		if row.OutboundID != 0 {
			name, ok := names[row.OutboundID]
			v.OutboundName, v.OutboundMissing = name, !ok
		}
		v.DialerProxyInboundID = row.DialerProxyInboundID
		if row.DialerProxyInboundID != 0 {
			v.DialerProxyInboundName = names[row.DialerProxyInboundID]
		}
		if node != nil {
			v.NodeName = node.Name
			v.NodeServerIP = node.ServerIP
		}
		if p := importedProxy(&row); p != nil {
			v.ImportedSummary = kernel.DescribeProxy(p)
			v.ImportedParams = kernel.ProxyParams(p)
			v.Extra = ""
		}
		v.Probe = h.inboundProbeView(&row)
		views = append(views, v)
	}
	response.WriteJSON(w, response.OK(views))
}

func (h *Handler) inboundCreate(w http.ResponseWriter, r *http.Request) {
	h.inboundSave(w, r, false)
}

func (h *Handler) inboundUpdate(w http.ResponseWriter, r *http.Request) {
	h.inboundSave(w, r, true)
}

func (h *Handler) inboundSave(w http.ResponseWriter, r *http.Request, update bool) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req inboundRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}

	now := time.Now().UnixMilli()
	var row model.NodeInbound
	var k *model.NodeKernel
	if update {
		existing, err := h.repo.GetNodeInbound(req.ID)
		if err != nil || existing == nil {
			response.WriteJSON(w, response.ErrDefault("节点服务不存在"))
			return
		}
		row = *existing
		if isExternalInbound(&row) {
			response.WriteJSON(w, response.ErrDefault("导入的节点请在“编辑”里修改地址和密码，或使用 /api/v1/inbound/patch"))
			return
		}
		k, err = h.repo.GetNodeKernel(row.KernelID)
		if err != nil || k == nil {
			response.WriteJSON(w, response.ErrDefault("内核不存在"))
			return
		}
	} else {
		if _, err := h.kernelNodeEligible(req.NodeID); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		var err error
		k, err = h.repo.GetNodeKernelByType(req.NodeID, strings.ToLower(strings.TrimSpace(req.KernelType)))
		if err != nil {
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
		if k == nil {
			response.WriteJSON(w, response.ErrDefault("请先在该服务器安装内核"))
			return
		}
		row = model.NodeInbound{KernelID: k.ID, NodeID: k.NodeID, CreatedTime: now, Enabled: 1}
	}
	h.saveManagedInbound(w, row, k, req, update)
}

func (h *Handler) inboundPatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		ID                   int64               `json:"id"`
		Name                 *string             `json:"name"`
		Host                 *string             `json:"host"`
		Port                 *int                `json:"port"`
		Remark               *string             `json:"remark"`
		OutboundID           *int64              `json:"outboundId"`
		DialerProxyInboundID *int64              `json:"dialerProxyInboundId"`
		OutboundBindIP       *string             `json:"outboundBindIp"`
		OutboundIPStrategy   *string             `json:"outboundIpStrategy"`
		ShareAddressMode     *string             `json:"shareAddressMode"`
		ShareHost            *string             `json:"shareHost"`
		SharePort            *int                `json:"sharePort"`
		RelayOnly            *bool               `json:"relayOnly"`
		AcceptProxyProtocol  *bool               `json:"acceptProxyProtocol"`
		RelayWhitelist       *bool               `json:"relayWhitelist"`
		WhitelistExtra       *string             `json:"whitelistExtra"`
		SplitRules           *[]kernel.SplitRule `json:"splitRules"`
		DefaultBlock         *bool               `json:"defaultBlock"`
		RateUpMbps           *int                `json:"rateUpMbps"`
		RateDownMbps         *int                `json:"rateDownMbps"`
		Enabled              *bool               `json:"enabled"`
		Tags                 *[]string           `json:"tags"`
		CDN                  *kernel.CDNConfig   `json:"cdn"`
		DryRun               bool                `json:"dryRun"`
	}
	if err := decodeJSON(r.Body, &req); err != nil || req.ID <= 0 {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	existing, err := h.repo.GetNodeInbound(req.ID)
	if err != nil || existing == nil {
		response.WriteJSON(w, response.ErrDefault("节点服务不存在"))
		return
	}
	if isExternalInbound(existing) {
		if req.OutboundID != nil || req.SplitRules != nil || req.OutboundBindIP != nil || req.OutboundIPStrategy != nil ||
			req.ShareAddressMode != nil || req.ShareHost != nil || req.SharePort != nil || req.AcceptProxyProtocol != nil ||
			req.RelayWhitelist != nil || req.WhitelistExtra != nil || req.CDN != nil ||
			req.RateUpMbps != nil || req.RateDownMbps != nil {
			response.WriteJSON(w, response.ErrDefault("外部导入节点仅支持修改 name/host/port/remark/relayOnly/dialerProxyInboundId/enabled/tags"))
			return
		}
		h.patchExternalInbound(w, *existing, req.Name, req.Host, req.Port, req.Remark, req.RelayOnly, req.DialerProxyInboundID, req.Enabled, req.Tags, req.DryRun)
		return
	}
	if req.Host != nil {
		response.WriteJSON(w, response.ErrDefault("托管入站请使用 shareAddressMode / shareHost 修改分享地址"))
		return
	}
	k, err := h.repo.GetNodeKernel(existing.KernelID)
	if err != nil || k == nil {
		response.WriteJSON(w, response.ErrDefault("内核不存在"))
		return
	}
	full := inboundRequest{
		ID:                   existing.ID,
		Name:                 req.Name,
		Port:                 req.Port,
		Remark:               req.Remark,
		OutboundID:           req.OutboundID,
		DialerProxyInboundID: req.DialerProxyInboundID,
		OutboundBindIP:       req.OutboundBindIP,
		OutboundIPStrategy:   req.OutboundIPStrategy,
		ShareAddressMode:     req.ShareAddressMode,
		ShareHost:            req.ShareHost,
		SharePort:            req.SharePort,
		RelayOnly:            req.RelayOnly,
		AcceptProxyProtocol:  req.AcceptProxyProtocol,
		RelayWhitelist:       req.RelayWhitelist,
		WhitelistExtra:       req.WhitelistExtra,
		SplitRules:           req.SplitRules,
		DefaultBlock:         req.DefaultBlock,
		RateUpMbps:           req.RateUpMbps,
		RateDownMbps:         req.RateDownMbps,
		Enabled:              req.Enabled,
		Tags:                 req.Tags,
		CDN:                  req.CDN,
		DryRun:               req.DryRun,
	}
	h.saveManagedInbound(w, *existing, k, full, true)
}

func (h *Handler) patchExternalInbound(w http.ResponseWriter, row model.NodeInbound, namePtr, hostPtr *string, portPtr *int, remarkPtr *string, relayOnlyPtr *bool, dialerPtr *int64, enabledPtr *bool, tagsPtr *[]string, dryRun bool) {
	oldName := row.Name
	oldHost, oldPort := row.Listen, row.Port

	if namePtr != nil {
		name := strings.TrimSpace(*namePtr)
		if name == "" || len([]rune(name)) > 100 {
			response.WriteJSON(w, response.ErrDefault("名称不能为空且不超过 100 字"))
			return
		}
		if row.SourceID != 0 && row.ImportedName == "" && name != row.Name {
			row.ImportedName = row.Name
		}
		row.Name = name
	}
	host := row.Listen
	if hostPtr != nil {
		host = strings.Trim(strings.TrimSpace(*hostPtr), "[]")
		if err := kernel.ValidateImportHost(host); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		row.ShareHost = host
	}
	port := row.Port
	if portPtr != nil {
		if *portPtr < 1 || *portPtr > 65535 {
			response.WriteJSON(w, response.ErrDefault("端口不正确"))
			return
		}
		port = *portPtr
	}
	if host != oldHost || port != oldPort {
		if proxy := importedProxy(&row); proxy != nil {
			proxy["server"], proxy["port"] = host, port
			raw, err := json.Marshal(proxy)
			if err != nil {
				response.WriteJSON(w, response.Err(-2, err.Error()))
				return
			}
			row.Extra = string(raw)
			row.Protocol = kernel.ProxyProtocol(proxy)
			row.Listen, row.Port = host, port
		} else {
			in, err := inboundFromModel(row)
			if err != nil {
				response.WriteJSON(w, response.ErrDefault(err.Error()))
				return
			}
			in.Listen, in.Port = host, port
			if err := applyInboundToModel(in, &row); err != nil {
				response.WriteJSON(w, response.Err(-2, err.Error()))
				return
			}
		}
	}
	if remarkPtr != nil {
		row.Remark = strings.TrimSpace(*remarkPtr)
	}
	if relayOnlyPtr != nil {
		row.RelayOnly = boolToInt(*relayOnlyPtr)
	}
	if dialerPtr != nil {
		row.DialerProxyInboundID = *dialerPtr
	}
	if enabledPtr != nil {
		row.Enabled = boolToInt(*enabledPtr)
	}
	if tagsPtr != nil {
		tags, err := normalizeTags(*tagsPtr)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		row.Tags = tags
	}
	if dryRun {
		response.WriteJSON(w, response.OK(map[string]interface{}{
			"dryRun":   true,
			"id":       row.ID,
			"external": true,
			"changed":  row.Name != oldName || row.Listen != oldHost || row.Port != oldPort,
			"after": map[string]interface{}{
				"id": row.ID, "name": row.Name, "host": row.Listen, "port": row.Port,
				"remark": row.Remark, "relayOnly": row.RelayOnly == 1,
				"dialerProxyInboundId": row.DialerProxyInboundID, "enabled": row.Enabled == 1,
			},
		}))
		return
	}
	row.UpdatedTime = time.Now().UnixMilli()
	if err := h.repo.SaveNodeInbound(&row); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	if oldName != row.Name {
		h.syncSubscriptionInboundRename(oldName, row.Name, false, false)
	}
	var warnings []string
	if row.Listen != oldHost || row.Port != oldPort {
		warnings = append(warnings, h.retargetRelays(&row)...)
	}
	warnings = append(warnings, h.applyChainReferrers(row.ID)...)
	if len(warnings) > 0 {
		response.WriteJSON(w, response.R{Code: 0, Msg: "已保存，但" + strings.Join(warnings, "；"), TS: row.UpdatedTime, Data: map[string]interface{}{"id": row.ID}})
		return
	}
	response.WriteJSON(w, response.OK(map[string]interface{}{"id": row.ID}))
}

func (h *Handler) saveManagedInbound(w http.ResponseWriter, row model.NodeInbound, k *model.NodeKernel, req inboundRequest, update bool) {
	now := time.Now().UnixMilli()
	oldName := row.Name
	oldMode := inboundShareMode(&row)
	var old kernel.Inbound
	if update {
		old, _ = inboundFromModel(row)
	}

	name := row.Name
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
	}
	if name == "" || len([]rune(name)) > 100 {
		response.WriteJSON(w, response.ErrDefault("名称不能为空且不超过 100 字"))
		return
	}

	shareHostInput := row.ShareHost
	if req.ShareHost != nil {
		shareHostInput = strings.TrimSpace(*req.ShareHost)
	}
	if len(shareHostInput) > 255 {
		response.WriteJSON(w, response.ErrDefault("分享地址过长"))
		return
	}

	mode := oldMode
	if req.ShareAddressMode != nil {
		mode = strings.TrimSpace(*req.ShareAddressMode)
	} else if req.ShareHost != nil {
		if shareHostInput != "" {
			mode = "custom"
		} else if mode == "custom" {
			mode = "auto"
		}
	}

	node, err := h.repo.GetNodeByID(row.NodeID)
	if err != nil || node == nil {
		response.WriteJSON(w, response.ErrDefault("服务器不存在"))
		return
	}
	targetEnabled := row.Enabled == 1
	if req.Enabled != nil {
		targetEnabled = *req.Enabled
	}
	if targetEnabled || (req.ShareAddressMode != nil && mode != oldMode) || (mode == "custom" && req.ShareHost != nil) {
		if err := validateShareAddress(mode, shareHostInput, node); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	sharePort := row.SharePort
	if req.SharePort != nil {
		sharePort = *req.SharePort
	}
	if sharePort < 0 || sharePort > 65535 {
		response.WriteJSON(w, response.ErrDefault("分享端口必须在 1-65535 之间（0 表示与监听端口一致）"))
		return
	}

	relayWhitelist := row.RelayWhitelist == 1
	if req.RelayWhitelist != nil {
		relayWhitelist = *req.RelayWhitelist
	}
	if req.RateUpMbps != nil || req.RateDownMbps != nil {
		up, down := row.RateUpMbps, row.RateDownMbps
		if req.RateUpMbps != nil {
			up = *req.RateUpMbps
		}
		if req.RateDownMbps != nil {
			down = *req.RateDownMbps
		}
		if err := validateInboundRates(node, up, down); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		row.RateUpMbps, row.RateDownMbps = up, down
	}
	row.ShareAddressMode = mode
	if mode != "custom" {
		shareHostInput = ""
	}

	protocol := old.Protocol
	if req.Protocol != nil && strings.TrimSpace(*req.Protocol) != "" {
		protocol = *req.Protocol
	}
	listen := old.Listen
	if req.Listen != nil && strings.TrimSpace(*req.Listen) != "" {
		listen = *req.Listen
	}
	port := old.Port
	if req.Port != nil && (*req.Port != 0 || !update) {
		port = *req.Port
	}
	settings := old.Settings
	if req.Settings != nil {
		settings = *req.Settings
		if update && old.Protocol == kernel.ProtocolShadowsocks && kernel.SS2022KeyLen(old.Settings.Method) > 0 {
			method := strings.TrimSpace(settings.Method)
			if method == "" {
				method = kernel.DefaultSSMethod
			}
			wasMetered := old.Settings.SSSubscriptionUsers
			isMetered := settings.SSSubscriptionUsers && kernel.SS2022KeyLen(method) > 0 &&
				strings.EqualFold(strings.TrimSpace(protocol), kernel.ProtocolShadowsocks)
			switch {
			case wasMetered && isMetered && method == old.Settings.Method && strings.TrimSpace(settings.Password) == "":
				settings.Password = old.Settings.Password
			case wasMetered != isMetered && strings.TrimSpace(settings.Password) == old.Settings.Password:
				settings.Password = ""
			}
		}
	}
	transport := old.Transport
	if req.Transport != nil {
		transport = *req.Transport
	}
	sec := old.Security
	requestedFallbackPort := 0
	if req.Security != nil {
		sec = req.Security.Security
		requestedFallbackPort = req.Security.RealityFallbackPort
		if update {
			// Keep secrets the client did not resend (the list hides PEM).
			if sec.Type == old.Security.Type && sec.CertMode == old.Security.CertMode &&
				sec.CertPEM == "" && sec.KeyPEM == "" {
				sec.CertPEM, sec.KeyPEM = old.Security.CertPEM, old.Security.KeyPEM
			}
			if sec.Type == kernel.SecurityTLS && sec.ECHEnabled && strings.TrimSpace(sec.ECHServerKeys) == "" && old.Security.ECHEnabled {
				pub := strings.ToLower(strings.TrimSpace(sec.ECHPublicName))
				if pub == "" || pub == old.Security.ECHPublicName {
					sec.ECHServerKeys = old.Security.ECHServerKeys
					sec.ECHConfigList = old.Security.ECHConfigList
					sec.ECHPublicName = old.Security.ECHPublicName
				}
			}
			if sec.CertMode == kernel.CertModeACME && sec.ACMEDNS == old.Security.ACMEDNS &&
				sec.ACMEDNSKey == "" && sec.ACMEDNSSecret == "" {
				sec.ACMEDNSKey, sec.ACMEDNSSecret = old.Security.ACMEDNSKey, old.Security.ACMEDNSSecret
			}
			if sec.Type == kernel.SecurityReality && sec.RealityNoSteal &&
				sec.RealityFallbackPort == 0 && old.Security.RealityFallbackPort > 0 {
				sec.RealityFallbackPort = old.Security.RealityFallbackPort
			}
		}
	}
	extra := old.Extra
	if req.Extra != nil {
		extra = json.RawMessage(strings.TrimSpace(*req.Extra))
	}
	acceptProxy := old.AcceptProxyProtocol
	if req.AcceptProxyProtocol != nil {
		acceptProxy = *req.AcceptProxyProtocol
	}

	in := kernel.Inbound{
		OutboundBindIP:      row.OutboundBindIP,
		OutboundIPStrategy:  row.OutboundIPStrategy,
		ID:                  row.ID,
		Protocol:            protocol,
		Listen:              listen,
		Port:                port,
		Settings:            settings,
		Transport:           transport,
		Security:            sec,
		Extra:               extra,
		AcceptProxyProtocol: acceptProxy,
	}
	if req.OutboundBindIP != nil {
		in.OutboundBindIP = strings.TrimSpace(*req.OutboundBindIP)
	}
	if req.OutboundIPStrategy != nil {
		in.OutboundIPStrategy = *req.OutboundIPStrategy
	}
	if err := validateOutboundBinding(k.KernelType, k.Version, in.OutboundIPStrategy, in.OutboundBindIP); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}

	whitelistExtra := row.WhitelistExtra
	if req.WhitelistExtra != nil {
		allowExtra, err := kernel.ParseAllowList(*req.WhitelistExtra)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		whitelistExtra = strings.Join(allowExtra, ", ")
	}
	if !update && in.Port == 0 {
		p, err := h.pickFreeInboundPort(row.NodeID, row.ID)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		in.Port = p
	}
	cdn := rowCDNConfig(row)
	if req.CDN != nil {
		copyCDN := *req.CDN
		cdn = &copyCDN
	}
	if cdn != nil && cdn.Enabled && in.Security.Type == kernel.SecurityTLS && strings.TrimSpace(in.Security.SNI) == "" && strings.TrimSpace(cdn.Domain) != "" {
		in.Security.SNI = strings.TrimSpace(cdn.Domain)
	}
	if in.Protocol == kernel.ProtocolTsubasa && strings.TrimSpace(in.Settings.TsubasaTunAddr) == "" {
		if existingRows, lerr := h.repo.ListNodeInboundsByKernel(k.ID); lerr == nil {
			var used []string
			for _, er := range existingRows {
				if er.ID == row.ID {
					continue
				}
				if ein, err := inboundFromModel(er); err == nil && ein.Settings.TsubasaTunAddr != "" {
					used = append(used, ein.Settings.TsubasaTunAddr)
				}
			}
			in.Settings.TsubasaTunAddr = kernel.NextTsubasaTunAddr(used)
		}
	}
	if err := kernel.Normalize(k.KernelType, &in); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if in.Protocol == kernel.ProtocolTsubasa && row.Enabled == 1 {
		if existingRows, lerr := h.repo.ListNodeInboundsByKernel(k.ID); lerr == nil {
			for _, er := range existingRows {
				if er.ID == row.ID || er.Enabled != 1 {
					continue
				}
				if ein, err := inboundFromModel(er); err == nil && ein.Settings.TsubasaTunAddr != "" && kernel.TsubasaSubnetsOverlap(in.Settings.TsubasaTunAddr, ein.Settings.TsubasaTunAddr) {
					response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("Tsubasa 隧道网段 %s 与入站「%s」（%s）冲突", in.Settings.TsubasaTunAddr, er.Name, ein.Settings.TsubasaTunAddr)))
					return
				}
			}
		}
	}
	if in.Security.Type == kernel.SecurityReality && in.Security.RealityNoSteal {
		autoFallback := (!update && (requestedFallbackPort <= 0 || h.realityFallbackPortBusy(row.NodeID, row.ID, in.Security.RealityFallbackPort, in.Port, in.Settings.BackendPort))) ||
			(update && requestedFallbackPort <= 0 && old.Security.RealityFallbackPort == 0 && h.realityFallbackPortBusy(row.NodeID, row.ID, in.Security.RealityFallbackPort, in.Port, in.Settings.BackendPort))
		if autoFallback && h.realityFallbackPortBusy(row.NodeID, row.ID, in.Security.RealityFallbackPort, in.Port, in.Settings.BackendPort) {
			fp, err := h.pickFreeRealityFallbackPort(row.NodeID, row.ID, in.Port, in.Settings.BackendPort)
			if err != nil {
				response.WriteJSON(w, response.ErrDefault(err.Error()))
				return
			}
			in.Security.RealityFallbackPort = fp
		}
	}
	mux, err := h.repo.GetNodePortMux(row.NodeID)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	wasMuxed := update && row.MuxPort > 0
	willMux := inboundEligibleForMux(in, k.KernelType, mux)
	if relayWhitelist && !willMux && strings.TrimSpace(node.NftError) != "" {
		// The agent stops a whitelisted kernel it cannot protect via nftables.
		response.WriteJSON(w, response.ErrDefault("该服务器无法使用入站白名单："+node.NftError))
		return
	}
	if in.Settings.SSSubscriptionUsers {
		if !meteredSSAllowed(node, k.KernelType) {
			response.WriteJSON(w, response.ErrDefault("SS 订阅独立密码需要服务器支持 nftables 或 Xray StatsService 流量计数："+node.NftError))
			return
		}
		if update {
			if msg := h.chainInUseMessage(&row); msg != "" {
				response.WriteJSON(w, response.ErrDefault(msg))
				return
			}
		}
	}
	if err := kernel.NormalizeCDNConfig(in, cdn); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if cdn != nil && cdn.Enabled {
		if cdn.PoolID > 0 {
			pool, err := h.repo.GetCFPool(cdn.PoolID)
			if err != nil {
				response.WriteJSON(w, response.Err(-2, err.Error()))
				return
			}
			if pool == nil {
				response.WriteJSON(w, response.ErrDefault("所选 CF 优选池不存在"))
				return
			}
		}
		if cdn.OnlyCFOrigin && !willMux && strings.TrimSpace(node.NftError) != "" {
			response.WriteJSON(w, response.ErrDefault("该服务器无法使用 Cloudflare 回源 IP 白名单："+node.NftError))
			return
		}
	}
	if in.Security.CertMode == kernel.CertModeACME && versionBelow(k.Version, 1, 14) {
		response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("自动申请证书需要 sing-box 1.14 及以上，服务器安装的是 %s", k.Version)))
		return
	}
	row.OutboundBindIP = in.OutboundBindIP
	row.OutboundIPStrategy = in.OutboundIPStrategy
	prevTargets := outboundTargets(row)

	outboundID := row.OutboundID
	if req.OutboundID != nil {
		outboundID = *req.OutboundID
	}
	splitRules := rowSplitRules(row)
	if req.SplitRules != nil {
		splitRules = *req.SplitRules
	}
	if err := h.setInboundRouting(&row, k.KernelType, k.Version, outboundID, splitRules, req.DefaultBlock); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if in.Protocol == kernel.ProtocolSnell && k.KernelType == kernel.TypeSingbox && versionBelow(k.Version, 1, 14) {
		response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("sing-box 内置 Snell 需要 1.14 及以上，服务器安装的是 %s", k.Version)))
		return
	}
	if in.Protocol == kernel.ProtocolSnell && k.KernelType == kernel.TypeSnell {
		if err := snellServes(k.Version, in.Settings.SnellVersion); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	if msg, err := h.inboundPortConflict(row.NodeID, k.KernelType, in, row.ID); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	} else if msg != "" {
		response.WriteJSON(w, response.ErrDefault(msg))
		return
	}

	addressChanged := update && (row.Listen != in.Listen || row.Port != in.Port)
	if addressChanged {
		preview := row
		preview.Listen = in.Listen
		preview.Port = in.Port
		if relays, rerr := h.repo.ListInboundRelays(row.ID); rerr == nil {
			for _, rel := range relays {
				if !rel.ForwardExists || rel.Managed != 1 {
					continue
				}
				if _, err := h.relayTarget(&preview, &tunnelRecord{ID: rel.TunnelID, Type: rel.TunnelType}); err != nil {
					response.WriteJSON(w, response.ErrDefault(err.Error()))
					return
				}
			}
		}
	}

	if err := applyInboundToModel(in, &row); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	if willMux {
		if row.MuxPort <= 0 || row.MuxPort == in.Port || row.MuxPort == in.Settings.BackendPort || row.MuxPort == in.Security.RealityFallbackPort {
			mp, err := h.pickFreeMuxPort(row.NodeID, row.ID, in.Port, in.Settings.BackendPort, in.Security.RealityFallbackPort)
			if err != nil {
				response.WriteJSON(w, response.ErrDefault(err.Error()))
				return
			}
			row.MuxPort = mp
		}
	} else {
		row.MuxPort = 0
	}
	row.CDNConfig = encodeCDNConfig(cdn)
	row.Name = name
	row.ShareHost = shareHostInput
	row.SharePort = sharePort
	if req.Remark != nil {
		row.Remark = strings.TrimSpace(*req.Remark)
	}
	prevAcceptProxy := row.AcceptProxyProtocol
	if req.RelayOnly != nil {
		row.RelayOnly = boolToInt(*req.RelayOnly)
	}
	row.AcceptProxyProtocol = boolToInt(acceptProxy)
	if row.AcceptProxyProtocol == 1 {
		// Clients cannot speak PROXY protocol, so direct access stops working.
		row.RelayOnly = 1
	}
	row.RelayWhitelist = boolToInt(relayWhitelist)
	row.WhitelistExtra = whitelistExtra
	if req.Enabled != nil {
		row.Enabled = boolToInt(*req.Enabled)
	}
	if req.DialerProxyInboundID != nil {
		row.DialerProxyInboundID = *req.DialerProxyInboundID
	}
	if req.Tags != nil {
		tags, err := normalizeTags(*req.Tags)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		row.Tags = tags
	}
	row.UpdatedTime = now

	if req.DryRun {
		var beforeHash string
		var beforeFiles []kernel.File
		if update {
			if bp, bh, berr := h.buildKernelApplyPayload(k); berr == nil {
				beforeHash = bh
				beforeFiles = redactKernelFiles(bp["files"])
			}
		}
		ap, afterHash, aerr := h.buildKernelApplyPayloadWithOverride(k, nil, &row)
		if aerr != nil {
			response.WriteJSON(w, response.ErrDefault(aerr.Error()))
			return
		}
		response.WriteJSON(w, response.OK(map[string]interface{}{
			"dryRun":      true,
			"id":          row.ID,
			"changed":     !update || beforeHash != afterHash,
			"beforeHash":  beforeHash,
			"afterHash":   afterHash,
			"beforeFiles": beforeFiles,
			"afterFiles":  redactKernelFiles(ap["files"]),
			"redacted":    true,
		}))
		return
	}

	if update {
		err = h.repo.SaveNodeInbound(&row)
	} else {
		err = h.repo.CreateNodeInbound(&row)
	}
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}

	var warnings []string
	if update && (oldName != row.Name || (oldMode == "dual") != (row.ShareAddressMode == "dual")) {
		h.syncSubscriptionInboundRename(oldName, row.Name, oldMode == "dual", row.ShareAddressMode == "dual")
	}
	if update && prevAcceptProxy != row.AcceptProxyProtocol {
		warnings = h.syncRelayProxyProtocol(row)
	}
	if addressChanged {
		warnings = append(warnings, h.retargetRelays(&row)...)
	}
	if err := h.applyKernel(k.ID, false); err != nil {
		warnings = append([]string{"下发到服务器失败: " + err.Error()}, warnings...)
	}
	if willMux || wasMuxed {
		if err := h.syncNodePortMuxIfEnabled(row.NodeID); err != nil {
			warnings = append(warnings, "下发端口复用配置失败: "+err.Error())
		}
	}
	if k.KernelType == kernel.TypeXray && nftCannotMark(node.NftError) && kernel.SS2022KeyLen(in.Settings.Method) > 0 {
		warnings = append(warnings, "该节点无完整网络权限且 Xray 无内置 NTP，若容器时钟偏差超过 30 秒，SS-2022 将无法连接；建议改用 sing-box")
	}
	if update {
		warnings = append(warnings, h.applyChainReferrers(row.ID)...)
	}
	warnings = append(warnings, h.applyChangedTargets(prevTargets, row)...)
	if len(warnings) > 0 {
		response.WriteJSON(w, response.R{Code: 0, Msg: "已保存，但" + strings.Join(warnings, "；"), TS: now, Data: map[string]interface{}{"id": row.ID}})
		return
	}
	response.WriteJSON(w, response.OK(map[string]interface{}{"id": row.ID}))
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func parseInboundPortCandidates(spec string) []int {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil
	}
	var seen [65536]bool
	count := 0
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			bounds := strings.SplitN(part, "-", 2)
			if len(bounds) != 2 {
				continue
			}
			start, err1 := strconv.Atoi(strings.TrimSpace(bounds[0]))
			end, err2 := strconv.Atoi(strings.TrimSpace(bounds[1]))
			if err1 != nil || err2 != nil || start < 1 || start > 65535 || end < 1 || end > 65535 {
				continue
			}
			if end < start {
				start, end = end, start
			}
			for p := start; p <= end; p++ {
				if !seen[p] {
					seen[p] = true
					count++
				}
			}
			continue
		}
		p, err := strconv.Atoi(part)
		if err != nil || p < 1 || p > 65535 {
			continue
		}
		if !seen[p] {
			seen[p] = true
			count++
		}
	}
	if count == 0 {
		return nil
	}
	out := make([]int, 0, count)
	for p := 1; p <= 65535; p++ {
		if seen[p] {
			out = append(out, p)
		}
	}
	return out
}

func (h *Handler) inboundOccupiedPortSet(nodeID, excludeInboundID int64) (map[int]bool, error) {
	occupied, err := h.repo.GetUsedPortsOnNodeExcludingInbound(nodeID, excludeInboundID)
	if err != nil {
		return nil, err
	}
	others, err := h.repo.ListNodeInboundsByNode(nodeID)
	if err != nil {
		return nil, err
	}
	for _, row := range others {
		if row.ID == excludeInboundID {
			continue
		}
		if in, err := inboundFromModel(row); err == nil {
			if bp := in.Settings.BackendPort; bp > 0 {
				occupied[bp] = true
			}
			if lo, hi := in.HopRange(); lo > 0 {
				for p := lo; p <= hi; p++ {
					occupied[p] = true
				}
			}
		}
	}
	return occupied, nil
}

func (h *Handler) pickFreeInboundPort(nodeID, excludeInboundID int64) (int, error) {
	spec, err := h.repo.GetNodePortRange(nodeID)
	if err != nil {
		return 0, err
	}
	spec = strings.TrimSpace(spec)
	var candidates []int
	if spec == "" {
		candidates = make([]int, 40000)
		for i := range candidates {
			candidates[i] = 20000 + i
		}
	} else {
		candidates = parseInboundPortCandidates(spec)
		if len(candidates) == 0 {
			return 0, fmt.Errorf("服务器端口范围（%s）无效，请检查服务器设置或手动指定端口", spec)
		}
	}

	occupied, err := h.inboundOccupiedPortSet(nodeID, excludeInboundID)
	if err != nil {
		return 0, err
	}

	var high, low []int
	for _, p := range candidates {
		if occupied[p] {
			continue
		}
		if p >= 1024 {
			high = append(high, p)
		} else {
			low = append(low, p)
		}
	}

	for _, pool := range [][]int{high, low} {
		// Partial Fisher-Yates shuffle picks uniformly at random without repeats.
		for i := 0; i < len(pool); i++ {
			j := i + rand.Intn(len(pool)-i)
			pool[i], pool[j] = pool[j], pool[i]
			port := pool[i]
			// Leave Protocol empty so random port picking avoids both TCP and UDP occupants.
			msg, err := h.inboundPortConflict(nodeID, "", kernel.Inbound{Port: port}, excludeInboundID)
			if err != nil {
				return 0, err
			}
			if msg == "" {
				return port, nil
			}
		}
	}
	if spec != "" {
		return 0, fmt.Errorf("服务器端口范围（%s）内未找到可用端口，请手动指定", spec)
	}
	return 0, errors.New("未找到可用端口，请手动指定")
}

func (h *Handler) realityFallbackPortBusy(nodeID, excludeInboundID int64, port int, extraForbidden ...int) bool {
	if port < 1024 || port > 65535 {
		return true
	}
	if h.nodeReservedLocalPorts(nodeID, excludeInboundID, extraForbidden...)[port] {
		return true
	}
	occ, err := h.repo.NodeForwardOrTunnelPortRangeOccupant(nodeID, port, port)
	return err != nil || occ != ""
}

func (h *Handler) pickFreeRealityFallbackPort(nodeID, excludeInboundID int64, extraForbidden ...int) (int, error) {
	used := h.nodeReservedLocalPorts(nodeID, excludeInboundID, extraForbidden...)
	for i := 0; i < 128; i++ {
		port := 20000 + rand.Intn(40000)
		if used[port] {
			continue
		}
		occ, err := h.repo.NodeForwardOrTunnelPortRangeOccupant(nodeID, port, port)
		if err != nil {
			return 0, err
		}
		if occ == "" {
			return port, nil
		}
	}
	return 0, errors.New("未找到可用的 Reality 回落端口，请手动指定")
}

// portSpan is a port range an inbound occupies on its node.
type portSpan struct {
	lo, hi int
	net    string // "tcp", "udp", or "tcp,udp" (empty treated as both)
	what   string
	isMain bool
}

func (s portSpan) String() string {
	if s.lo == s.hi {
		return fmt.Sprintf("%s %d", s.what, s.lo)
	}
	return fmt.Sprintf("%s %d-%d", s.what, s.lo, s.hi)
}

func (s portSpan) overlaps(o portSpan) bool { return s.lo <= o.hi && o.lo <= s.hi }

// networksOverlap reports whether two L4 protocol lists ("tcp", "udp",
// "tcp,udp") share at least one protocol. Empty is treated as both.
func networksOverlap(a, b string) bool {
	aTCP, aUDP := networkFlags(a)
	bTCP, bUDP := networkFlags(b)
	return (aTCP && bTCP) || (aUDP && bUDP)
}

func networkFlags(net string) (tcp, udp bool) {
	if strings.TrimSpace(net) == "" {
		return true, true
	}
	for _, part := range strings.Split(net, ",") {
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "tcp":
			tcp = true
		case "udp":
			udp = true
		}
	}
	if !tcp && !udp {
		return true, true
	}
	return tcp, udp
}

// inboundSpans lists the ports an inbound needs: its listen port, the
// loopback backend of a ShadowTLS front, and the UDP port-hopping range.
func inboundSpans(kernelType string, in kernel.Inbound) []portSpan {
	netSpec := "tcp,udp"
	if in.Protocol != "" {
		netSpec = in.NetworkOn(kernelType)
	}
	spans := []portSpan{{lo: in.Port, hi: in.Port, net: netSpec, what: "端口", isMain: true}}
	if bp := in.Settings.BackendPort; bp > 0 {
		spans = append(spans, portSpan{lo: bp, hi: bp, net: "tcp,udp", what: "后端端口"})
	}
	if in.Security.Type == kernel.SecurityReality && in.Security.RealityNoSteal && in.Security.RealityFallbackPort > 0 {
		spans = append(spans, portSpan{lo: in.Security.RealityFallbackPort, hi: in.Security.RealityFallbackPort, net: "tcp", what: "Reality 回落端口"})
	}
	if lo, hi := in.HopRange(); lo > 0 {
		spans = append(spans, portSpan{lo: lo, hi: hi, net: "udp", what: "端口跳跃范围"})
	}
	return spans
}

// inboundPortConflict describes the first clash between the ports an
// inbound needs and what already runs on the node ("" when there is none).
// TCP-only and UDP-only inbounds may share a port number on the same node,
// and multiple SNI-bearing TCP inbounds may share the node's configured
// NodePortMux port when their SNIs are distinct.
func (h *Handler) inboundPortConflict(nodeID int64, kernelType string, in kernel.Inbound, excludeInboundID int64) (string, error) {
	mainNet := "tcp,udp"
	if in.Protocol != "" {
		mainNet = in.NetworkOn(kernelType)
	}
	spans := inboundSpans(kernelType, in)
	for _, sp := range spans {
		occ, err := h.repo.NodeForwardOrTunnelPortRangeOccupant(nodeID, sp.lo, sp.hi)
		if err != nil {
			return "", err
		}
		if occ != "" {
			return fmt.Sprintf("%s 已被%s占用", sp, occ), nil
		}
	}
	for _, sp := range spans {
		if sp.lo == sp.hi {
			continue
		}
		// A hop range inside the node's forwarding range would capture the
		// UDP traffic of forwards created there later.
		spec, err := h.repo.GetNodePortRange(nodeID)
		if err != nil {
			return "", err
		}
		if lo, hi := parsePortRangeMinMax(spec); lo > 0 && sp.overlaps(portSpan{lo: lo, hi: hi}) {
			return fmt.Sprintf("%s 与服务器的转发端口段 %s 重叠", sp, spec), nil
		}
	}

	mux, err := h.repo.GetNodePortMux(nodeID)
	if err != nil {
		return "", err
	}
	muxEnabled := mux != nil && mux.Enabled == 1 && mux.Port > 0
	inMuxed := muxEnabled && in.Protocol != "" && in.Port == mux.Port && networkHasTCP(mainNet)

	if muxEnabled {
		// Auto-picked ports (Protocol == "") must not collide with the mux port.
		if in.Protocol == "" && in.Port == mux.Port {
			return fmt.Sprintf("端口 %d 已被端口复用占用", mux.Port), nil
		}
		for _, sp := range spans {
			if !sp.isMain && networkHasTCP(sp.net) && sp.overlaps(portSpan{lo: mux.Port, hi: mux.Port}) {
				return fmt.Sprintf("%s 与端口复用端口 %d 冲突", sp, mux.Port), nil
			}
		}
	}

	var inSNI string
	if inMuxed {
		if in.AcceptProxyProtocol {
			return "端口复用入站暂不支持开启「获取真实 IP (PROXY protocol)」", nil
		}
		inSNI = inboundMuxSNI(in)
		if inSNI == "" {
			return fmt.Sprintf("服务器已开启端口 %d 复用，TCP 入站需配置 TLS / Reality / ShadowTLS 的 SNI 域名", mux.Port), nil
		}
		for _, ext := range parseMuxRulesJSON(mux.Rules) {
			if normalizeMuxSNI(ext.SNI) == inSNI {
				return fmt.Sprintf("SNI「%s」与端口复用的外部规则冲突", inSNI), nil
			}
		}
	}

	others, err := h.repo.ListNodeInboundsByNode(nodeID)
	if err != nil {
		return "", err
	}
	kernelTypeByID := make(map[int64]string)
	if len(others) > 0 {
		kernels, err := h.repo.ListNodeKernels(nodeID)
		if err != nil {
			return "", err
		}
		for _, k := range kernels {
			kernelTypeByID[k.ID] = k.KernelType
		}
	}
	for _, row := range others {
		if row.ID == excludeInboundID {
			continue
		}
		otherKT := kernelTypeByID[row.KernelID]
		var otherSpans []portSpan
		var other kernel.Inbound
		var otherMuxed bool
		if parsed, err := inboundFromModel(row); err == nil {
			other = parsed
			otherNet := other.NetworkOn(otherKT)
			otherMuxed = muxEnabled && row.Port == mux.Port && networkHasTCP(otherNet)
			otherSpans = inboundSpans(otherKT, other)
		} else if row.Port > 0 {
			otherSpans = []portSpan{{lo: row.Port, hi: row.Port, net: "tcp,udp", what: "端口", isMain: true}}
		}
		if row.MuxPort > 0 {
			otherSpans = append(otherSpans, portSpan{lo: row.MuxPort, hi: row.MuxPort, net: "tcp", what: "复用内部端口"})
		}
		for _, os := range otherSpans {
			for _, sp := range spans {
				if !sp.overlaps(os) || !networksOverlap(sp.net, os.net) {
					continue
				}
				if os.isMain {
					if sp.isMain && inMuxed && otherMuxed {
						if inSNI == inboundMuxSNI(other) {
							return fmt.Sprintf("端口 %d 复用时，SNI「%s」与入站「%s」冲突", mux.Port, inSNI, row.Name), nil
						}
						continue
					}
					return fmt.Sprintf("%s 已被其他节点服务（%s）占用", sp, row.Name), nil
				}
				return fmt.Sprintf("%s 与入站「%s」的%s 冲突", sp, row.Name, os), nil
			}
		}
	}
	return "", nil
}

func (h *Handler) inboundDelete(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	row, err := h.repo.GetNodeInbound(id)
	if err != nil || row == nil {
		response.WriteJSON(w, response.ErrDefault("节点服务不存在"))
		return
	}
	if msg := h.chainInUseMessage(row); msg != "" {
		response.WriteJSON(w, response.ErrDefault(msg))
		return
	}
	deletedNames, deletedIDs := h.collectInboundDeletedRefs(*row)
	h.removeInboundRelays(id)
	if err := h.repo.DeleteNodeInbound(id); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	h.pruneSubscriptionDeletedRefs(deletedNames, deletedIDs)
	for _, target := range outboundTargets(*row) {
		h.applyWhitelistedTarget(target)
	}
	if isExternalInbound(row) {
		response.WriteJSON(w, response.OKEmpty())
		return
	}
	var warnings []string
	if err := h.applyKernel(row.KernelID, false); err != nil {
		warnings = append(warnings, "下发到服务器失败: "+err.Error())
	}
	if row.MuxPort > 0 {
		if err := h.syncNodePortMuxIfEnabled(row.NodeID); err != nil {
			warnings = append(warnings, "更新端口复用失败: "+err.Error())
		}
	}
	if len(warnings) > 0 {
		response.WriteJSON(w, response.R{Code: 0, Msg: "已删除，但" + strings.Join(warnings, "；"), TS: time.Now().UnixMilli()})
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// inboundBatchDelete removes several inbounds and their relays, then pushes
// each affected kernel's config once instead of once per inbound.
func (h *Handler) inboundBatchDelete(w http.ResponseWriter, r *http.Request) {
	ids := idsFromBody(r, w)
	if ids == nil {
		return
	}
	s := 0
	f := 0
	failures := make([]batchFailureDetail, 0)
	var targetIDs []int64
	var deletedRows []model.NodeInbound
	kernelIDs := make([]int64, 0)
	seenKernel := make(map[int64]bool)
	muxNodeIDs := make(map[int64]bool)
	relays, _ := h.repo.ListInboundRelays(0)
	for _, id := range ids {
		row, err := h.repo.GetNodeInbound(id)
		if err != nil || row == nil {
			f++
			failures = appendBatchFailureReason(failures, id, "", "节点服务不存在")
			continue
		}
		if msg := h.chainInUseMessage(row); msg != "" && !batchDeletesReferrers(ids, h.chainReferrers(id)) {
			f++
			failures = appendBatchFailureReason(failures, id, row.Name, msg)
			continue
		}
		h.removeInboundRelays(id)
		if err := h.repo.DeleteNodeInbound(id); err != nil {
			f++
			failures = appendBatchFailure(failures, id, row.Name, err)
			continue
		}
		s++
		deletedRows = append(deletedRows, *row)
		if !isExternalInbound(row) {
			if !seenKernel[row.KernelID] {
				seenKernel[row.KernelID] = true
				kernelIDs = append(kernelIDs, row.KernelID)
			}
			if row.MuxPort > 0 {
				muxNodeIDs[row.NodeID] = true
			}
		}
		targetIDs = append(targetIDs, outboundTargets(*row)...)
	}
	if len(deletedRows) > 0 {
		byInbound := make(map[int64]bool, len(deletedRows))
		var deletedNames []string
		var deletedIDs []int64
		for _, r := range deletedRows {
			byInbound[r.ID] = true
			deletedIDs = append(deletedIDs, r.ID)
			deletedNames = append(deletedNames, r.Name)
			if inboundShareMode(&r) == "dual" {
				deletedNames = append(deletedNames, r.Name+dualStackV6Suffix)
			}
		}
		for _, rel := range relays {
			if byInbound[rel.InboundID] {
				deletedNames = append(deletedNames, rel.Name)
			}
		}
		h.pruneSubscriptionDeletedRefs(deletedNames, deletedIDs)
	}
	msg := "操作成功"
	if errs := h.applyKernelsConcurrent(kernelIDs, false); len(errs) > 0 {
		for _, kernelID := range kernelIDs {
			if err := errs[kernelID]; err != nil {
				msg = "已删除，但下发到服务器失败: " + err.Error()
			}
		}
	}
	muxIDs := make([]int64, 0, len(muxNodeIDs))
	for nodeID := range muxNodeIDs {
		muxIDs = append(muxIDs, nodeID)
	}
	if errs := h.syncNodePortMuxesConcurrent(muxIDs); len(errs) > 0 {
		for _, nodeID := range muxIDs {
			if err := errs[nodeID]; err != nil {
				msg = "已删除，但更新端口复用失败: " + err.Error()
			}
		}
	}
	h.applyWhitelistedTargetsConcurrent(targetIDs)
	response.WriteJSON(w, response.R{
		Code: 0,
		Msg:  msg,
		Data: batchOperationResult{SuccessCount: s, FailCount: f, Failures: failures},
		TS:   time.Now().UnixMilli(),
	})
}

// inboundBatchToggle enables or disables several inbounds, then pushes each
// affected kernel's config once.
func (h *Handler) inboundBatchToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		IDs     []int64 `json:"ids"`
		Enabled bool    `json:"enabled"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	if len(req.IDs) == 0 {
		response.WriteJSON(w, response.ErrDefault("ids不能为空"))
		return
	}
	s := 0
	f := 0
	failures := make([]batchFailureDetail, 0)
	kernelIDs := make([]int64, 0)
	seenKernel := make(map[int64]bool)
	muxNodeIDs := make(map[int64]bool)
	now := time.Now().UnixMilli()
	for _, id := range req.IDs {
		row, err := h.repo.GetNodeInbound(id)
		if err != nil || row == nil {
			f++
			failures = appendBatchFailureReason(failures, id, "", "节点服务不存在")
			continue
		}
		if (row.Enabled == 1) == req.Enabled {
			s++
			continue
		}
		row.Enabled = boolToInt(req.Enabled)
		row.UpdatedTime = now
		if err := h.repo.SaveNodeInbound(row); err != nil {
			f++
			failures = appendBatchFailure(failures, id, row.Name, err)
			continue
		}
		s++
		if !isExternalInbound(row) {
			if !seenKernel[row.KernelID] {
				seenKernel[row.KernelID] = true
				kernelIDs = append(kernelIDs, row.KernelID)
			}
			if row.MuxPort > 0 {
				muxNodeIDs[row.NodeID] = true
			}
		}
	}
	msg := "操作成功"
	if errs := h.applyKernelsConcurrent(kernelIDs, false); len(errs) > 0 {
		for _, kernelID := range kernelIDs {
			if err := errs[kernelID]; err != nil {
				msg = "已保存，但下发到服务器失败: " + err.Error()
			}
		}
	}
	muxIDs := make([]int64, 0, len(muxNodeIDs))
	for nodeID := range muxNodeIDs {
		muxIDs = append(muxIDs, nodeID)
	}
	if errs := h.syncNodePortMuxesConcurrent(muxIDs); len(errs) > 0 {
		for _, nodeID := range muxIDs {
			if err := errs[nodeID]; err != nil {
				msg = "已保存，但更新端口复用失败: " + err.Error()
			}
		}
	}
	response.WriteJSON(w, response.R{
		Code: 0,
		Msg:  msg,
		Data: batchOperationResult{SuccessCount: s, FailCount: f, Failures: failures},
		TS:   time.Now().UnixMilli(),
	})
}

func (h *Handler) inboundToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		ID      int64 `json:"id"`
		Enabled bool  `json:"enabled"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	row, err := h.repo.GetNodeInbound(req.ID)
	if err != nil || row == nil {
		response.WriteJSON(w, response.ErrDefault("节点服务不存在"))
		return
	}
	row.Enabled = boolToInt(req.Enabled)
	row.UpdatedTime = time.Now().UnixMilli()
	if err := h.repo.SaveNodeInbound(row); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	if isExternalInbound(row) {
		response.WriteJSON(w, response.OKEmpty())
		return
	}
	if err := h.applyKernel(row.KernelID, false); err != nil {
		response.WriteJSON(w, response.R{Code: 0, Msg: "已保存，但下发到服务器失败: " + err.Error(), TS: row.UpdatedTime})
		return
	}
	if row.MuxPort > 0 {
		if err := h.syncNodePortMuxIfEnabled(row.NodeID); err != nil {
			response.WriteJSON(w, response.R{Code: 0, Msg: "已保存，但更新端口复用失败: " + err.Error(), TS: row.UpdatedTime})
			return
		}
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) inboundResetTraffic(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	if err := h.repo.ResetNodeInboundTraffic(id, time.Now().UnixMilli()); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) inboundRegenerate(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	row, err := h.repo.GetNodeInbound(id)
	if err != nil || row == nil {
		response.WriteJSON(w, response.ErrDefault("节点服务不存在"))
		return
	}
	if isExternalInbound(row) {
		response.WriteJSON(w, response.ErrDefault("导入的节点由原服务器管理，不能在面板里更换密钥"))
		return
	}
	k, err := h.repo.GetNodeKernel(row.KernelID)
	if err != nil || k == nil {
		response.WriteJSON(w, response.ErrDefault("内核不存在"))
		return
	}
	in, err := inboundFromModel(*row)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if err := kernel.Regenerate(k.KernelType, &in); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if err := applyInboundToModel(in, row); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	row.UpdatedTime = time.Now().UnixMilli()
	if err := h.repo.SaveNodeInbound(row); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	if err := h.applyKernel(k.ID, false); err != nil {
		response.WriteJSON(w, response.R{Code: 0, Msg: "已重新生成，但下发到服务器失败: " + err.Error(), TS: row.UpdatedTime})
		return
	}
	if warnings := h.applyChainReferrers(row.ID); len(warnings) > 0 {
		response.WriteJSON(w, response.R{Code: 0, Msg: "已重新生成，但" + strings.Join(warnings, "；"), TS: row.UpdatedTime})
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// ---- dispatch ----

type agentKernelState struct {
	Type       string   `json:"type"`
	Running    bool     `json:"running"`
	Enabled    bool     `json:"enabled"`
	Pid        int      `json:"pid"`
	Version    string   `json:"version"`
	ConfigHash string   `json:"configHash"`
	Error      string   `json:"error"`
	Restarts   int      `json:"restarts"`
	StartedAt  int64    `json:"startedAt"`
	Logs       []string `json:"logs,omitempty"`
}

type agentKernelCounter struct {
	InboundID int64  `json:"inboundId"`
	Proto     string `json:"proto"`
	Dir       string `json:"dir"`
	Bytes     int64  `json:"bytes"`
}

type agentUserCounter struct {
	ID    int64  `json:"id"`
	Dir   string `json:"dir"`
	Bytes int64  `json:"bytes"`
}

type agentKernelStatus struct {
	Kernels      []agentKernelState   `json:"kernels"`
	Counters     []agentKernelCounter `json:"counters"`
	Users        []agentUserCounter   `json:"users"`
	UserIPs      []agentUserOnlineIP  `json:"userIps"`
	Epoch        string               `json:"epoch"`
	NftAvailable bool                 `json:"nftAvailable"`
	NftError     string               `json:"nftError"`
	StatsCapable bool                 `json:"statsCapable"`
	StatsUsers   []agentUserCounter   `json:"statsUsers"`
	StatsEpoch   string               `json:"statsEpoch"`
	Mux          *agentMuxState       `json:"mux,omitempty"`
}

func remarshal(in interface{}, out interface{}) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// buildKernelApplyPayload renders the kernel's enabled inbounds into the
// KernelApply command body.
func (h *Handler) buildKernelApplyPayload(k *model.NodeKernel) (map[string]interface{}, string, error) {
	return h.buildKernelApplyPayloadWith(k, nil)
}

// buildKernelApplyPayloadWith takes realm forwards to force on or off
// (realm.go).
func (h *Handler) buildKernelApplyPayloadWith(k *model.NodeKernel, realmOverride map[int64]bool) (map[string]interface{}, string, error) {
	return h.buildKernelApplyPayloadWithOverride(k, realmOverride, nil)
}

func (h *Handler) buildKernelApplyPayloadWithOverride(k *model.NodeKernel, realmOverride map[int64]bool, overrideInbound *model.NodeInbound) (map[string]interface{}, string, error) {
	return h.buildKernelApplyPayloadWithOptions(k, realmOverride, overrideInbound, false)
}

func (h *Handler) buildKernelApplyPayloadWithOptions(k *model.NodeKernel, realmOverride map[int64]bool, overrideInbound *model.NodeInbound, allowGitHubLookup bool) (map[string]interface{}, string, error) {
	info, ok := kernel.Lookup(k.KernelType)
	if !ok || !info.Implemented {
		return nil, "", fmt.Errorf("暂不支持内核 %s", k.KernelType)
	}
	if info.Relay {
		return h.buildRealmApplyPayload(k, info, realmOverride)
	}
	rows, err := h.repo.ListNodeInboundsByKernel(k.ID)
	if err != nil {
		return nil, "", err
	}
	if overrideInbound != nil {
		replaced := false
		for i := range rows {
			if overrideInbound.ID > 0 && rows[i].ID == overrideInbound.ID {
				rows[i] = *overrideInbound
				replaced = true
				break
			}
		}
		if !replaced {
			rows = append(rows, *overrideInbound)
		}
	}
	mux, _ := h.repo.GetNodePortMux(k.NodeID)
	inbounds := make([]kernel.Inbound, 0, len(rows))
	ports := make([]map[string]interface{}, 0, len(rows))
	users, trackedInbounds := h.activeUsersByInboundWithTracking(time.Now())
	trackOnlineIPs := false
	node, _ := h.repo.GetNodeByID(k.NodeID)
	for _, row := range rows {
		if row.Enabled != 1 {
			continue
		}
		if err := validateOutboundBinding(k.KernelType, k.Version, row.OutboundIPStrategy, row.OutboundBindIP); err != nil {
			return nil, "", err
		}
		in, err := inboundFromModel(row)
		if err != nil {
			return nil, "", err
		}
		muxed := mux != nil && mux.Enabled == 1 && row.MuxPort > 0 && inboundEligibleForMux(in, k.KernelType, mux)
		if muxed {
			in.Listen = "127.0.0.1"
			in.Port = row.MuxPort
		}
		if in.SupportsUsers() && !(in.Settings.SSSubscriptionUsers && !meteredSSAllowed(node, k.KernelType)) {
			in.Users = users[in.ID]
			if len(in.Users) > 0 && trackedInbounds[in.ID] {
				trackOnlineIPs = true
			}
		}
		if in.Via, err = h.inboundVia(row); err != nil {
			return nil, "", err
		}
		if in.Split, err = h.inboundSplit(row); err != nil {
			return nil, "", err
		}
		inbounds = append(inbounds, in)
		port := map[string]interface{}{"inboundId": in.ID, "port": in.Port, "network": in.NetworkOn(k.KernelType)}
		if lo, hi := in.HopRange(); lo > 0 {
			port["hopFrom"], port["hopTo"] = lo, hi
		}
		cdn := rowCDNConfig(row)
		// For muxed inbounds, the SNI multiplexer enforces the allowlist on
		// the real client IP before dialing 127.0.0.1:<MuxPort>.
		if !muxed && (row.RelayWhitelist == 1 || (cdn != nil && cdn.Enabled && cdn.OnlyCFOrigin)) {
			port["allow"] = h.inboundAllowList(row)
		}
		// Speed limits, enforced by the agent on the port (agent 3.6.4+;
		// older agents ignore them, which saving warns about).
		if row.RateUpMbps > 0 {
			port["limitUpMbps"] = row.RateUpMbps
		}
		if row.RateDownMbps > 0 {
			port["limitDownMbps"] = row.RateDownMbps
		}
		ports = append(ports, port)
	}
	proxy := ""
	if enabled, proxyURL := h.getGithubProxyConfig(); enabled {
		proxy = proxyURL
	}
	useXrayStats := k.KernelType == kernel.TypeXray && node != nil && !isLiteForwardMode(node.ForwardMode) && node.StatsCapable == 1 && strings.TrimSpace(node.NftError) != ""
	cfgMap, _ := h.repo.GetConfigsByNames([]string{singboxNTPModeConfigKey, singboxCacheFileConfigKey})
	ntpMode := strings.ToLower(strings.TrimSpace(cfgMap[singboxNTPModeConfigKey]))
	singboxNTP := ntpMode == "always" || (ntpMode != "never" && node != nil && nftCannotMark(node.NftError))
	singboxNoCacheFile := strings.EqualFold(strings.TrimSpace(cfgMap[singboxCacheFileConfigKey]), "false")

	rendered, err := kernel.RenderWith(k.KernelType, inbounds, kernel.RenderOptions{
		RuleSetMirror:      proxy,
		SingboxHTTPClient:  kernelCaps(k.Version).SingboxHTTPClient,
		SingboxSnell:       kernelCaps(k.Version).SingboxSnell,
		SingboxPreferGoDNS: kernelCaps(k.Version).SingboxPreferGoDNS,
		NoUserMarks:        node != nil && strings.TrimSpace(node.NftError) != "",
		KernelStats:        useXrayStats,
		SingboxNTP:         singboxNTP,
		SingboxNoCacheFile: singboxNoCacheFile,
		TrackOnlineIPs:     trackOnlineIPs,
	})
	if err != nil {
		return nil, "", err
	}
	download, err := kernel.ResolveDownload(info, k.Version, proxy)
	if err != nil {
		return nil, "", err
	}
	download = resolveGitHubKernelDownloadCached(info, k.Version, proxy, download, allowGitHubLookup)
	payload := map[string]interface{}{
		"type":     k.KernelType,
		"version":  k.Version,
		"download": download,
		"files":    rendered.Files,
		"args":     rendered.Args,
		"hash":     rendered.Hash,
		"enabled":  k.Enabled == 1 && !rendered.Idle,
		"ports":    ports,
	}
	if len(rendered.UserMarks) > 0 {
		payload["userMarks"] = rendered.UserMarks
	}
	if rendered.StatsAddr != "" {
		payload["statsAddr"] = rendered.StatsAddr
	}
	if k.KernelType == kernel.TypeXray {
		// The agent keeps the 分流 data files next to Xray up to date.
		payload["geoData"] = kernel.XrayGeoData(proxy)
	}
	if len(rendered.Processes) > 0 {
		payload["processes"] = rendered.Processes
	}
	if len(rendered.Extras) > 0 {
		extras := make([]map[string]interface{}, 0, len(rendered.Extras))
		for _, name := range rendered.Extras {
			if name != kernel.ShadowTLSExtra {
				return nil, "", fmt.Errorf("未知的附加程序 %s", name)
			}
			d, err := kernel.ExtraDownload(kernel.ShadowTLSDownload(), kernel.ShadowTLSVersion, proxy)
			if err != nil {
				return nil, "", err
			}
			extras = append(extras, map[string]interface{}{"name": name, "version": kernel.ShadowTLSVersion, "download": d})
		}
		payload["extras"] = extras
	}
	return payload, rendered.Hash, nil
}

type kernelVersionItem struct {
	Version     string `json:"version"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"publishedAt,omitempty"`
}

type kernelReleaseAsset struct {
	Name               string `json:"name"`
	Digest             string `json:"digest"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type kernelReleaseDetail struct {
	TagName string               `json:"tag_name"`
	Draft   bool                 `json:"draft"`
	Assets  []kernelReleaseAsset `json:"assets"`
}

var kernelVersionCache = struct {
	sync.Mutex
	at    map[string]time.Time
	items map[string][]kernelVersionItem
}{at: map[string]time.Time{}, items: map[string][]kernelVersionItem{}}

var kernelReleaseAssetCache = struct {
	sync.Mutex
	at     map[string]time.Time
	items  map[string]kernelReleaseDetail
	failAt map[string]time.Time
}{at: map[string]time.Time{}, items: map[string]kernelReleaseDetail{}, failAt: map[string]time.Time{}}

var kernelGitHubAPIBase = githubAPIBase

func releaseAssetCacheKey(repo, tag string) string {
	if tag == "" {
		return repo + "@latest"
	}
	return repo + "@" + tag
}

func cachedKernelReleaseDetail(repo, tag string) (kernelReleaseDetail, bool) {
	key := releaseAssetCacheKey(repo, tag)
	kernelReleaseAssetCache.Lock()
	defer kernelReleaseAssetCache.Unlock()
	if rel, ok := kernelReleaseAssetCache.items[key]; ok {
		return rel, true
	}
	return kernelReleaseDetail{}, false
}

func fetchKernelReleaseDetail(repo, tag string) (kernelReleaseDetail, error) {
	key := releaseAssetCacheKey(repo, tag)
	kernelReleaseAssetCache.Lock()
	if at, ok := kernelReleaseAssetCache.at[key]; ok && time.Since(at) < 30*time.Minute {
		cached := kernelReleaseAssetCache.items[key]
		kernelReleaseAssetCache.Unlock()
		return cached, nil
	}
	stale, hasStale := kernelReleaseAssetCache.items[key]
	if kernelReleaseAssetCache.failAt != nil {
		if fat, ok := kernelReleaseAssetCache.failAt[key]; ok && time.Since(fat) < kernelReleaseFailTTL {
			kernelReleaseAssetCache.Unlock()
			if hasStale {
				return stale, nil
			}
			return kernelReleaseDetail{}, errors.New("GitHub API 暂时不可用（已缓存失败状态）")
		}
	}
	kernelReleaseAssetCache.Unlock()

	recordFailure := func(err error) (kernelReleaseDetail, error) {
		kernelReleaseAssetCache.Lock()
		if kernelReleaseAssetCache.failAt == nil {
			kernelReleaseAssetCache.failAt = map[string]time.Time{}
		}
		kernelReleaseAssetCache.failAt[key] = time.Now()
		kernelReleaseAssetCache.Unlock()
		if hasStale {
			return stale, nil
		}
		return kernelReleaseDetail{}, err
	}

	endpoint := fmt.Sprintf("%s/repos/%s/releases/tags/%s", kernelGitHubAPIBase, repo, tag)
	if tag == "" {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/latest", kernelGitHubAPIBase, repo)
	}
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return recordFailure(err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: kernelReleaseFetchTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return recordFailure(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return recordFailure(fmt.Errorf("GitHub API 返回 %d", resp.StatusCode))
	}
	var rel kernelReleaseDetail
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return recordFailure(err)
	}
	kernelReleaseAssetCache.Lock()
	if kernelReleaseAssetCache.failAt != nil {
		delete(kernelReleaseAssetCache.failAt, key)
	}
	kernelReleaseAssetCache.at[key] = time.Now()
	kernelReleaseAssetCache.items[key] = rel
	kernelReleaseAssetCache.Unlock()
	return rel, nil
}

// resolveGitHubKernelDownload resolves concrete asset URLs and SHA-256 digests
// on the panel so NAT/lite nodes never have to hit api.github.com themselves.
func resolveGitHubKernelDownload(info kernel.Info, requestedVersion, proxy string, download map[string]interface{}) map[string]interface{} {
	return resolveGitHubKernelDownloadCached(info, requestedVersion, proxy, download, true)
}

func resolveGitHubKernelDownloadCached(info kernel.Info, requestedVersion, proxy string, download map[string]interface{}, allowNetwork bool) map[string]interface{} {
	gh, ok := download["github"].(map[string]interface{})
	if !ok {
		return download
	}
	repo, _ := gh["repo"].(string)
	if strings.TrimSpace(repo) == "" {
		return download
	}
	tag, _ := gh["tag"].(string)
	var (
		rel kernelReleaseDetail
		err error
	)
	if allowNetwork {
		rel, err = fetchKernelReleaseDetail(repo, tag)
		if err != nil {
			return download
		}
	} else {
		var ok bool
		rel, ok = cachedKernelReleaseDetail(repo, tag)
		if !ok {
			return download
		}
	}
	version := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	if version == "" {
		version = normalizeKernelVersion(requestedVersion)
	}
	if version == "" || strings.EqualFold(version, "latest") {
		return download
	}
	next, err := kernel.ResolveDownload(info, version, proxy)
	if err != nil {
		return download
	}
	nextGH, _ := next["github"].(map[string]interface{})
	assetTpl, _ := nextGH["asset"].(string)
	archMap, _ := next["archMap"].(map[string]string)
	if assetTpl == "" || len(archMap) == 0 {
		return next
	}
	byName := make(map[string]string, len(rel.Assets))
	for _, a := range rel.Assets {
		digest := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(a.Digest), "sha256:"))
		if len(digest) == 64 {
			byName[a.Name] = digest
		}
	}
	sha256Map := make(map[string]string, len(archMap))
	for _, arch := range archMap {
		name := strings.NewReplacer("{VERSION}", version, "{ARCH}", arch).Replace(assetTpl)
		if digest, ok := byName[name]; ok {
			sha256Map[arch] = digest
		}
	}
	if len(sha256Map) > 0 {
		next["sha256"] = sha256Map
	}
	return next
}

// kernelReleaseVersions lists recent releases of a kernel from GitHub,
// cached for 30 minutes. Kernels with a pinned list return that list.
func kernelReleaseVersions(info kernel.Info) ([]kernelVersionItem, error) {
	if len(info.Versions) > 0 {
		out := make([]kernelVersionItem, 0, len(info.Versions))
		for _, v := range info.Versions {
			out = append(out, kernelVersionItem{Version: v})
		}
		return out, nil
	}
	if info.ReleaseRepo == "" {
		return nil, nil
	}
	kernelVersionCache.Lock()
	defer kernelVersionCache.Unlock()
	if at, ok := kernelVersionCache.at[info.Type]; ok && time.Since(at) < 30*time.Minute {
		return kernelVersionCache.items[info.Type], nil
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get(fmt.Sprintf("%s/repos/%s/releases?per_page=30", githubAPIBase, info.ReleaseRepo))
	if err != nil {
		return nil, fmt.Errorf("获取版本列表失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("获取版本列表失败: GitHub 返回 %d", resp.StatusCode)
	}
	releases, err := decodeReleases(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("解析版本列表失败: %v", err)
	}
	out := make([]kernelVersionItem, 0, len(releases))
	for _, r := range releases {
		if r.Draft {
			continue
		}
		v := normalizeKernelVersion(r.TagName)
		if v == "" || v == "latest" {
			continue
		}
		out = append(out, kernelVersionItem{Version: v, Prerelease: r.Prerelease, PublishedAt: r.PublishedAt})
	}
	kernelVersionCache.at[info.Type] = time.Now()
	kernelVersionCache.items[info.Type] = out
	return out, nil
}

// decodeReleases reads GitHub's release list one release at a time. Releases
// with many assets (sing-box ships dozens per release) can exceed the size
// limit; the releases read before the cut are kept, newest first.
func decodeReleases(r io.Reader) ([]githubRelease, error) {
	dec := json.NewDecoder(r)
	if tok, err := dec.Token(); err != nil {
		return nil, err
	} else if tok != json.Delim('[') {
		return nil, fmt.Errorf("不是版本列表")
	}
	var out []githubRelease
	for dec.More() {
		var rel githubRelease
		if err := dec.Decode(&rel); err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		out = append(out, rel)
	}
	return out, nil
}

func (h *Handler) kernelVersions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		KernelType string `json:"kernelType"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	info, ok := kernel.Lookup(req.KernelType)
	if !ok || !info.Implemented {
		response.WriteJSON(w, response.ErrDefault("未知内核"))
		return
	}
	items, err := kernelReleaseVersions(info)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	response.WriteJSON(w, response.OK(items))
}

// versionBelow reports whether a concrete "x.y[.z]" version is older than
// major.minor (or major.minor.patch); "latest" and unparsable versions are not.
func versionBelow(version string, major, minor int, patch ...int) bool {
	parts := strings.SplitN(strings.TrimPrefix(version, "v"), ".", 3)
	if len(parts) < 2 {
		return false
	}
	ma, err1 := strconv.Atoi(parts[0])
	mi, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	if ma != major {
		return ma < major
	}
	if mi != minor {
		return mi < minor
	}
	if len(patch) == 0 {
		return false
	}
	if len(parts) < 3 {
		return patch[0] > 0
	}
	pa, err := strconv.Atoi(parts[2])
	return err == nil && pa < patch[0]
}

// snellMajor returns the protocol major version a Snell binary serves.
func snellMajor(version string) int {
	switch {
	case strings.HasPrefix(version, "4."):
		return 4
	case strings.HasPrefix(version, "6."):
		return 6
	}
	return 5
}

// snellServes reports whether a snell-server version accepts clients of a
// protocol version: 5.x also serves v4, while 6.x serves v6 only.
func snellServes(version string, client int) error {
	major := snellMajor(version)
	switch {
	case major == 6 && client != 6:
		return fmt.Errorf("Snell %s 只接受 v6 客户端：请把入站改成 v6，或安装 Snell 5.0.1", version)
	case client > major:
		return fmt.Errorf("服务器安装的是 Snell %s，不支持 v%d 客户端", version, client)
	}
	return nil
}

// checkKernelVersionFits refuses to install a kernel version that cannot
// serve an existing inbound: a Snell binary older than the protocol version
// the inbound advertises, or a sing-box before 1.14 under inbounds that need
// it (built-in Snell, ACME certificates).
func (h *Handler) checkKernelVersionFits(kernelID int64, kernelType, version string) error {
	rows, err := h.repo.ListNodeInboundsByKernel(kernelID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := validateOutboundBinding(kernelType, version, row.OutboundIPStrategy, row.OutboundBindIP); err != nil {
			return fmt.Errorf("入站 %s：%v", row.Name, err)
		}
		in, err := inboundFromModel(row)
		if err != nil {
			continue
		}
		switch kernelType {
		case kernel.TypeSnell:
			if err := snellServes(version, in.Settings.SnellVersion); err != nil {
				return fmt.Errorf("入站 %s 使用 Snell v%d，不能安装 %s", row.Name, in.Settings.SnellVersion, version)
			}
		case kernel.TypeSingbox:
			if !versionBelow(version, 1, 14) {
				continue
			}
			if in.Protocol == kernel.ProtocolSnell {
				return fmt.Errorf("入站 %s 使用 sing-box 内置 Snell，需要 1.14 及以上", row.Name)
			}
			if in.Security.CertMode == kernel.CertModeACME {
				return fmt.Errorf("入站 %s 自动申请证书，需要 sing-box 1.14 及以上", row.Name)
			}
			for _, id := range outboundTargets(row) {
				if t, err := h.repo.GetNodeInbound(id); err == nil && t != nil && t.Protocol == kernel.ProtocolSnell {
					return fmt.Errorf("入站 %s 经 Snell 节点 %s 出站，需要 sing-box 1.14 及以上", row.Name, t.Name)
				}
			}
		}
	}
	return nil
}

func kernelNeedsBinaryDownload(k *model.NodeKernel, install bool) bool {
	if k == nil {
		return install
	}
	return install || k.InstalledVersion == "" || (k.Version != "latest" && !strings.Contains(k.InstalledVersion, k.Version))
}

// runBoundedIDs runs fn concurrently over unique positive IDs with bounded parallelism.
func runBoundedIDs(ids []int64, limit int, fn func(int64) error) map[int64]error {
	unique := make([]int64, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return nil
	}
	if len(unique) == 1 {
		if err := fn(unique[0]); err != nil {
			return map[int64]error{unique[0]: err}
		}
		return nil
	}
	if limit <= 0 {
		limit = maxConcurrentKernelPushes
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs map[int64]error
	for _, id := range unique {
		wg.Add(1)
		sem <- struct{}{}
		go func(id int64) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(id); err != nil {
				mu.Lock()
				if errs == nil {
					errs = make(map[int64]error)
				}
				errs[id] = err
				mu.Unlock()
			}
		}(id)
	}
	wg.Wait()
	return errs
}

func (h *Handler) applyKernelsConcurrent(kernelIDs []int64, install bool) map[int64]error {
	return runBoundedIDs(kernelIDs, maxConcurrentKernelPushes, func(id int64) error {
		return h.applyKernel(id, install)
	})
}

func (h *Handler) syncNodePortMuxesConcurrent(nodeIDs []int64) map[int64]error {
	return runBoundedIDs(nodeIDs, maxConcurrentKernelPushes, func(nodeID int64) error {
		return h.syncNodePortMuxIfEnabled(nodeID)
	})
}

// applyKernel pushes the current configuration of a kernel to its node. An
// offline node is not an error for persistence: the kernel stays pending and
// is reconciled when the agent reconnects.
func (h *Handler) applyKernel(kernelID int64, install bool) error {
	return h.applyKernelWith(kernelID, install, nil)
}

func (h *Handler) applyKernelWith(kernelID int64, install bool, realmOverride map[int64]bool) error {
	unlock := lockKernelApply(kernelID)
	defer unlock()

	k, err := h.repo.GetNodeKernel(kernelID)
	if err != nil {
		return err
	}
	if k == nil {
		return errors.New("内核不存在")
	}
	if k.KernelType == kernel.TypeTsubasa {
		if node, _ := h.repo.GetNodeByID(k.NodeID); node != nil {
			if err := validateTsubasaNode(node); err != nil {
				return err
			}
		}
	}
	needsDownload := kernelNeedsBinaryDownload(k, install)
	payload, hash, err := h.buildKernelApplyPayloadWithOptions(k, realmOverride, nil, needsDownload)
	now := time.Now().UnixMilli()
	if err != nil {
		_ = h.repo.UpdateNodeKernelFields(k.ID, map[string]interface{}{
			"status": kernelStatusError, "last_error": err.Error(), "updated_time": now,
		})
		return err
	}
	_ = h.repo.UpdateNodeKernelFields(k.ID, map[string]interface{}{"config_hash": hash, "updated_time": now})

	timeout := kernelCommandTimeout
	if install {
		timeout = kernelApplyTimeout
	} else if needsDownload {
		timeout = kernelAutoDownloadTimeout
	}
	res, err := h.sendNodeCommandWithTimeout(k.NodeID, "KernelApply", payload, timeout, false, false)
	now = time.Now().UnixMilli()
	if err != nil {
		status := kernelStatusError
		if strings.Contains(err.Error(), "不在线") {
			status = kernelStatusPending
		}
		_ = h.repo.UpdateNodeKernelFields(k.ID, map[string]interface{}{
			"status": status, "last_error": err.Error(), "updated_time": now,
		})
		return err
	}

	var state agentKernelState
	_ = remarshal(res.Data, &state)
	fields := map[string]interface{}{
		"applied_hash": hash,
		"status":       kernelStateStatus(state, k.Enabled == 1),
		"last_error":   state.Error,
		"updated_time": now,
	}
	if state.Version != "" {
		fields["installed_version"] = truncate(state.Version, 100)
	}
	return h.repo.UpdateNodeKernelFields(k.ID, fields)
}

func kernelStateStatus(state agentKernelState, enabled bool) string {
	switch {
	case state.Running:
		return kernelStatusRunning
	case !enabled:
		return kernelStatusStopped
	case state.Error != "":
		return kernelStatusError
	default:
		return kernelStatusStopped
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// reconcileNodeKernels re-applies every kernel of a node, e.g. after the agent
// reconnects. The agent skips work when the config hash is unchanged.
func (h *Handler) reconcileNodeKernels(nodeID int64) {
	kernels, err := h.repo.ListNodeKernels(nodeID)
	if err != nil {
		return
	}
	for _, k := range kernels {
		// A reconnecting agent may have to download the kernel again (the
		// server was reinstalled), so allow an install's time.
		if err := h.applyKernel(k.ID, true); err != nil {
			log.Printf("kernel reconcile failed node_id=%d kernel=%s err=%v", nodeID, k.KernelType, err)
		}
	}
	if err := h.syncNodePortMuxIfEnabled(nodeID); err != nil {
		log.Printf("port mux reconcile failed node_id=%d err=%v", nodeID, err)
	}
	// Also runs when the panel has no kernel left on the node, so kernels
	// deleted while it was offline get removed.
	h.pollNodeKernels(nodeID, true)
}

// refreshNodeKernelStatus polls one node for kernel state and traffic.
func (h *Handler) refreshNodeKernelStatus(nodeID int64) {
	h.pollNodeKernels(nodeID, false)
}

func (h *Handler) pollNodeKernels(nodeID int64, evenIfNone bool) {
	h.pollNodeKernelsWith(nodeID, evenIfNone, true)
}

func (h *Handler) pollNodeKernelsWith(nodeID int64, evenIfNone bool, triggerSubSync bool) {
	kernels, err := h.repo.ListNodeKernels(nodeID)
	if err != nil {
		return
	}
	mux, _ := h.repo.GetNodePortMux(nodeID)
	hasMux := mux != nil && mux.Enabled == 1
	if len(kernels) == 0 && !hasMux && !evenIfNone {
		return
	}
	sequence, err := h.repo.NextCounterSnapshot(nodeID, "kernel")
	if err != nil {
		log.Printf("counter sequence failed: %v", err)
		return
	}
	statsSequence, err := h.repo.NextCounterSnapshot(nodeID, "kernel_stats")
	if err != nil {
		log.Printf("stats counter sequence failed: %v", err)
		return
	}

	res, err := h.sendNodeCommandWithTimeout(nodeID, "KernelStatus", map[string]interface{}{}, kernelCommandTimeout, false, false)
	if err != nil {
		return // offline, or an agent without kernel support
	}
	var status agentKernelStatus
	if err := remarshal(res.Data, &status); err != nil {
		log.Printf("kernel status decode failed node_id=%d err=%v", nodeID, err)
		return
	}
	nftErr := strings.TrimSpace(status.NftError)
	if status.NftAvailable {
		nftErr = ""
	}
	nftChanged, err := h.repo.SetNodeNftError(nodeID, truncate(nftErr, 500))
	if err != nil {
		log.Printf("nft status save failed node_id=%d err=%v", nodeID, err)
	}
	statsChanged, err := h.repo.SetNodeStatsCapable(nodeID, status.StatsCapable)
	if err != nil {
		log.Printf("stats capable save failed node_id=%d err=%v", nodeID, err)
	}
	// Whether users get marked outbounds or Xray StatsService depends on the
	// node's nftables permission and StatsCapable flag. Re-render when that
	// may have changed the config, including the first poll after an upgrade.
	reapplied := map[int64]bool{}
	if nftChanged || statsChanged || strings.TrimSpace(nftErr) != "" {
		for _, k := range kernels {
			if k.AppliedHash != k.ConfigHash || k.ConfigHash == "" {
				continue // never applied, or a failed apply left for the user
			}
			if _, hash, err := h.buildKernelApplyPayload(&k); err == nil && hash != k.ConfigHash {
				reapplied[k.ID] = true
				go func(id int64) {
					if err := h.applyKernel(id, false); err != nil {
						log.Printf("kernel re-apply after nft change failed kernel_id=%d err=%v", id, err)
					}
				}(k.ID)
			}
		}
	}

	now := time.Now().UnixMilli()
	h.reconcilePolledNodePortMux(nodeID, mux, status.Mux, now)
	byType := make(map[string]agentKernelState, len(status.Kernels))
	for _, s := range status.Kernels {
		byType[s.Type] = s
	}
	known := make(map[string]struct{}, len(kernels))
	for _, k := range kernels {
		known[k.KernelType] = struct{}{}
	}
	for t := range byType {
		if _, ok := known[t]; ok {
			continue
		}
		// Deleted from the panel while the node was offline: the agent
		// restored it from its local state, so remove it now.
		if _, err := h.sendNodeCommandWithTimeout(nodeID, "KernelControl", map[string]interface{}{
			"type": t, "action": "remove",
		}, kernelCommandTimeout, false, true); err != nil {
			log.Printf("kernel orphan removal failed node_id=%d kernel=%s err=%v", nodeID, t, err)
		}
	}
	for _, k := range kernels {
		if reapplied[k.ID] {
			continue
		}
		s, ok := byType[k.KernelType]
		if !ok || s.ConfigHash != k.ConfigHash {
			// Skip drift re-apply while the node is paused by traffic guard.
			if node, _ := h.repo.GetNodeByID(nodeID); node != nil && node.TrafficPaused {
				continue
			}
			// The agent lost a config it had acknowledged (reinstall, state
			// wipe): push it again. A failed apply is left for the user or
			// the next reconnect instead of retrying a download every poll.
			if k.AppliedHash != k.ConfigHash || k.ConfigHash == "" {
				continue
			}
			go func(id int64) {
				if err := h.applyKernel(id, true); err != nil {
					log.Printf("kernel drift re-apply failed kernel_id=%d err=%v", id, err)
				}
			}(k.ID)
			continue
		}
		newStatus := kernelStateStatus(s, k.Enabled == 1)
		if newStatus == kernelStatusError && k.Status != kernelStatusError {
			msg := fmt.Sprintf("服务器：%s\n内核：%s", h.nodeLabel(nodeID), k.KernelType)
			if s.Error != "" {
				msg += "\n错误：" + truncate(s.Error, 300)
			}
			h.notifyForNode(nodeID, notifyEventKernelError, "内核运行出错", msg)
		}
		fields := map[string]interface{}{
			"status":       newStatus,
			"last_error":   s.Error,
			"applied_hash": s.ConfigHash,
			"updated_time": now,
		}
		if s.Version != "" {
			fields["installed_version"] = truncate(s.Version, 100)
		}
		_ = h.repo.UpdateNodeKernelFields(k.ID, fields)
	}

	h.applyNodeOnlineIPs(nodeID, status.UserIPs, time.UnixMilli(now))

	hasNftTraffic := status.NftAvailable && (len(status.Counters) > 0 || len(status.Users) > 0)
	hasStatsTraffic := len(status.StatsUsers) > 0
	if !hasNftTraffic && !hasStatsTraffic {
		return
	}
	nftApplied := false
	statsApplied := false
	if hasNftTraffic {
		samples := make([]repo.InboundCounterSample, 0, len(status.Counters))
		var realmCounters []agentKernelCounter
		for _, c := range status.Counters {
			if _, ok := kernel.RealmForwardID(c.InboundID); ok {
				realmCounters = append(realmCounters, c)
				continue
			}
			samples = append(samples, repo.InboundCounterSample{
				InboundID: c.InboundID,
				Protocol:  c.Proto,
				Direction: c.Dir,
				Epoch:     status.Epoch,
				Bytes:     c.Bytes,
			})
		}
		var batch flowUploadBatch
		var quotas map[int64]*model.UserQuotaView
		var err error
		nftApplied, err = h.repo.ApplyCounterSnapshot(nodeID, "kernel", sequence, status.Epoch, func(tx *repo.Repository) error {
			if len(status.Users) > 0 {
				users := make([]repo.SubscriptionCounterSample, 0, len(status.Users))
				for _, c := range status.Users {
					users = append(users, repo.SubscriptionCounterSample{SubscriptionID: c.ID, Direction: c.Dir, Bytes: c.Bytes})
				}
				if err := tx.ApplySubscriptionCounterSamples(nodeID, status.Epoch, users, now); err != nil {
					return err
				}
			}
			if err := tx.ApplyInboundCounterSamples(samples, now); err != nil {
				return err
			}
			batch, quotas, err = (&Handler{repo: tx}).applyRealmCountersTx(nodeID, status.Epoch, realmCounters, time.UnixMilli(now))
			return err
		})
		if err != nil {
			log.Printf("kernel nft traffic apply failed node_id=%d err=%v", nodeID, err)
		} else if nftApplied {
			h.enforceFlowUploadBatch(nodeID, batch, quotas)
		}
	}
	if hasStatsTraffic {
		var err error
		statsApplied, err = h.repo.ApplyCounterSnapshot(nodeID, "kernel_stats", statsSequence, status.StatsEpoch, func(tx *repo.Repository) error {
			users := make([]repo.SubscriptionCounterSample, 0, len(status.StatsUsers))
			for _, c := range status.StatsUsers {
				users = append(users, repo.SubscriptionCounterSample{SubscriptionID: c.ID, Direction: c.Dir, Source: "stats", Bytes: c.Bytes})
			}
			return tx.ApplySubscriptionCounterSamples(nodeID, status.StatsEpoch, users, now)
		})
		if err != nil {
			log.Printf("kernel stats traffic apply failed node_id=%d err=%v", nodeID, err)
		}
	}
	if triggerSubSync && ((nftApplied && len(status.Users) > 0) || (statsApplied && len(status.StatsUsers) > 0)) {
		h.syncSubscriptions(time.UnixMilli(now))
	}

}

func (h *Handler) runKernelStatusLoop(ctx context.Context) {
	defer h.jobsWG.Done()
	ticker := time.NewTicker(kernelStatusInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		nodeIDs, err := h.repo.ListKernelNodeIDs()
		if err != nil {
			log.Printf("kernel status node lookup failed: %v", err)
			continue
		}
		for _, nodeID := range nodeIDs {
			node, err := h.repo.GetNodeByID(nodeID)
			if err != nil || node == nil || node.Status != 1 || isLiteForwardMode(node.ForwardMode) {
				continue
			}
			h.refreshNodeKernelStatus(nodeID)
		}
	}
}

// nftCannotMark reports whether a node's nftables error (as the agent
// reported it) means the agent lacks CAP_NET_ADMIN: then it may not set
// socket marks either, and marked outbounds fail every dial with
// "operation not permitted".
func nftCannotMark(nftErr string) bool {
	msg := strings.ToLower(nftErr)
	for _, s := range []string{"权限", "operation not permitted", "permission denied", "you must be root"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func meteredSSAllowed(node *model.Node, kernelType string) bool {
	if node == nil {
		return false
	}
	return strings.TrimSpace(node.NftError) == "" ||
		(kernelType == kernel.TypeXray && node.StatsCapable == 1 && !isLiteForwardMode(node.ForwardMode))
}

var minTsubasaAgent = [3]int{4, 0, 0}

func validateTsubasaNode(node *model.Node) error {
	if node == nil {
		return nil
	}
	if isLiteForwardMode(node.ForwardMode) {
		return errors.New("轻量模式服务器不支持 Tsubasa 内核")
	}
	if node.Version.Valid {
		fields := strings.Fields(node.Version.String)
		ver := node.Version.String
		if len(fields) > 0 {
			ver = fields[0]
		}
		if versionBelow(ver, minTsubasaAgent[0], minTsubasaAgent[1], minTsubasaAgent[2]) {
			return fmt.Errorf("Tsubasa 内核需要服务器 agent %d.%d.%d 或更新，这台服务器是 %s，请先升级 agent",
				minTsubasaAgent[0], minTsubasaAgent[1], minTsubasaAgent[2], node.Version.String)
		}
	}
	return nil
}
