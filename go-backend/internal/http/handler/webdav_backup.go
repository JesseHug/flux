package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/store/model"
)

// Backups uploaded to a user-provided WebDAV directory as plain or age-encrypted
// FLUX JSON backup snapshots, with configurable retention pruning.

const (
	webdavConfigURL             = "webdav_url"
	webdavConfigUsername        = "webdav_username"
	webdavConfigPassword        = "webdav_password"
	webdavConfigDir             = "webdav_dir"
	webdavConfigEncryptMode     = "webdav_encrypt_mode"
	webdavConfigAgeRecipients   = "webdav_age_recipients"
	webdavConfigEncryptPassword = "webdav_encrypt_password"
	webdavConfigInterval        = "webdav_interval_hours"
	webdavConfigKeepCount       = "webdav_keep_count"
	webdavConfigLastAt          = "webdav_last_at"
	webdavConfigLastUpload      = "webdav_last_upload"
	webdavConfigLastError       = "webdav_last_error"
	webdavConfigLastHash        = "webdav_last_hash"
	webdavConfigLastFile        = "webdav_last_file"
	webdavConfigMonthlyLimitMB  = "webdav_monthly_limit_mb"
	webdavConfigMonthKey        = "webdav_month_key"
	webdavConfigMonthBytes      = "webdav_month_bytes"
	webdavConfigLastSize        = "webdav_last_size"

	webdavDefaultDir            = "flux-backup"
	webdavDefaultKeepCount      = 7
	webdavMaxKeepCount          = 90
	webdavDefaultMonthlyLimitMB = 500
	webdavMaxMonthlyLimitMB     = 102400
	webdavFilePrefix            = "flux-backup-"
)

var (
	webdavCheckInterval = 5 * time.Minute
	webdavMu            sync.Mutex
)

func webdavKeepCountFromConfig(cfg map[string]string) int {
	raw := strings.TrimSpace(cfg[webdavConfigKeepCount])
	if raw == "" {
		return webdavDefaultKeepCount
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 || v > webdavMaxKeepCount {
		return webdavDefaultKeepCount
	}
	return v
}

func webdavMonthlyLimitMBFromConfig(cfg map[string]string) int {
	raw, ok := cfg[webdavConfigMonthlyLimitMB]
	if !ok || strings.TrimSpace(raw) == "" {
		return webdavDefaultMonthlyLimitMB
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v < 0 || (v > 0 && (v < 10 || v > webdavMaxMonthlyLimitMB)) {
		return webdavDefaultMonthlyLimitMB
	}
	return v
}

func webdavCurrentMonthKey(now time.Time) string {
	return now.Local().Format("2006-01")
}

func webdavMonthUploadedBytes(cfg map[string]string, now time.Time) (string, int64) {
	curKey := webdavCurrentMonthKey(now)
	if strings.TrimSpace(cfg[webdavConfigMonthKey]) != curKey {
		return curKey, 0
	}
	v, err := strconv.ParseInt(strings.TrimSpace(cfg[webdavConfigMonthBytes]), 10, 64)
	if err != nil || v < 0 {
		return curKey, 0
	}
	return curKey, v
}

func webdavInt64Config(cfg map[string]string, key string) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(cfg[key]), 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func formatQuotaMB(bytes int64) string {
	return fmt.Sprintf("%.2f MB", float64(bytes)/(1024*1024))
}

func normalizeWebDAVURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return "", errText("WebDAV 地址格式不正确，请填写 http:// 或 https:// 开头的完整地址")
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

func normalizeWebDAVDir(raw string) (string, error) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	cleaned = strings.Trim(cleaned, "/")
	if cleaned == "" {
		return webdavDefaultDir, nil
	}
	if strings.ContainsAny(cleaned, "?#") {
		return "", errText("远程目录名称不能包含 ? 或 #")
	}
	parts := strings.Split(cleaned, "/")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." {
			return "", errText("远程目录路径不合法")
		}
		out = append(out, seg)
	}
	return strings.Join(out, "/"), nil
}

func webdavDirURL(baseURL, dir string) string {
	base := strings.TrimRight(baseURL, "/")
	if dir == "" {
		return base + "/"
	}
	parts := strings.Split(dir, "/")
	escaped := make([]string, 0, len(parts))
	for _, seg := range parts {
		escaped = append(escaped, url.PathEscape(seg))
	}
	return base + "/" + strings.Join(escaped, "/") + "/"
}

func webdavFileURL(baseURL, dir, name string) string {
	return webdavDirURL(baseURL, dir) + url.PathEscape(name)
}

func isWebDAVBackupFileName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	if strings.ContainsAny(name, `/\?#`) || strings.Contains(name, "..") {
		return false
	}
	if name == gistFileName || name == gistFileName+".age" {
		return true
	}
	return strings.HasPrefix(name, webdavFilePrefix) &&
		(strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.age"))
}

func webdavEffectiveEncryptMode(cfg map[string]string) string {
	if raw := strings.TrimSpace(cfg[webdavConfigEncryptMode]); raw != "" {
		if m, err := normalizeBackupEncryptMode(raw); err == nil {
			return m
		}
	}
	if cfg[webdavConfigEncryptPassword] != "" {
		return backupEncryptAgePassphrase
	}
	return backupEncryptNone
}

func webdavDo(ctx context.Context, method, targetURL, username, password, contentType string, headers map[string]string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, targetURL, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", "flux-panel")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if username != "" || password != "" {
		req.SetBasicAuth(username, password)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("连接 WebDAV 失败：%v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, gistMaxBackupBytes*2))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

const webdavPropfindBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:getlastmodified/><d:getcontentlength/><d:resourcetype/></d:prop></d:propfind>`

func webdavStatusError(code int, prefix string) error {
	switch code {
	case http.StatusUnauthorized:
		return errText("WebDAV 认证失败，请检查用户名或密码")
	case http.StatusForbidden:
		return errText("WebDAV 拒绝访问，请检查账号权限或应用密码")
	case http.StatusNotFound:
		return errText(prefix + "：路径不存在（404）")
	default:
		return fmt.Errorf("%s：WebDAV 返回 HTTP %d", prefix, code)
	}
}

func webdavProbe(ctx context.Context, baseURL, username, password string) error {
	target := strings.TrimRight(baseURL, "/") + "/"
	code, _, err := webdavDo(ctx, "PROPFIND", target, username, password, "application/xml; charset=utf-8", map[string]string{"Depth": "0"}, []byte(webdavPropfindBody))
	if err != nil {
		return err
	}
	if code == http.StatusMultiStatus || (code >= 200 && code <= 299) {
		return nil
	}
	return webdavStatusError(code, "连接测试失败")
}

func webdavEnsureDir(ctx context.Context, baseURL, dir, username, password string) error {
	if dir == "" {
		return nil
	}
	cur := strings.TrimRight(baseURL, "/")
	for _, seg := range strings.Split(dir, "/") {
		cur += "/" + url.PathEscape(seg)
		code, _, err := webdavDo(ctx, "MKCOL", cur+"/", username, password, "", nil, nil)
		if err != nil {
			return err
		}
		if (code >= 200 && code <= 299) || code == http.StatusMethodNotAllowed {
			continue
		}
		return webdavStatusError(code, "创建远程目录失败")
	}
	return nil
}

func webdavPut(ctx context.Context, fileURL, username, password, contentType string, data []byte) error {
	if contentType == "" {
		contentType = "application/json; charset=utf-8"
	}
	code, _, err := webdavDo(ctx, http.MethodPut, fileURL, username, password, contentType, nil, data)
	if err != nil {
		return err
	}
	if code >= 200 && code <= 299 {
		return nil
	}
	return webdavStatusError(code, "上传文件失败")
}

func webdavGet(ctx context.Context, fileURL, username, password string) ([]byte, error) {
	code, data, err := webdavDo(ctx, http.MethodGet, fileURL, username, password, "", nil, nil)
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return nil, errText("备份文件在 WebDAV 上已不存在")
	}
	if code < 200 || code > 299 {
		return nil, webdavStatusError(code, "下载备份失败")
	}
	return data, nil
}

func webdavDelete(ctx context.Context, fileURL, username, password string) error {
	code, _, err := webdavDo(ctx, http.MethodDelete, fileURL, username, password, "", nil, nil)
	if err != nil {
		return err
	}
	if code == http.StatusNotFound || (code >= 200 && code <= 299) {
		return nil
	}
	return webdavStatusError(code, "清理旧备份失败")
}

type webdavMultiStatus struct {
	Responses []webdavResponseXML `xml:"response"`
}

type webdavResponseXML struct {
	Href      string              `xml:"href"`
	PropStats []webdavPropStatXML `xml:"propstat"`
}

type webdavPropStatXML struct {
	Prop   webdavPropXML `xml:"prop"`
	Status string        `xml:"status"`
}

type webdavPropXML struct {
	LastModified  string                 `xml:"getlastmodified"`
	ContentLength string                 `xml:"getcontentlength"`
	ResourceType  *webdavResourceTypeXML `xml:"resourcetype"`
}

type webdavResourceTypeXML struct {
	Collection *struct{} `xml:"collection"`
}

type webdavFileView struct {
	Name       string `json:"name"`
	ModifiedAt int64  `json:"modifiedAt"`
	Size       int64  `json:"size"`
}

func parseWebDAVModTime(raw, fileName string) int64 {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{http.TimeFormat, time.RFC1123Z, time.RFC3339, time.RFC1123} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UnixMilli()
		}
	}
	if strings.HasPrefix(fileName, webdavFilePrefix) && len(fileName) >= len(webdavFilePrefix)+15 {
		stamp := fileName[len(webdavFilePrefix) : len(webdavFilePrefix)+15]
		if ts, err := time.ParseInLocation("20060102-150405", stamp, time.Local); err == nil {
			return ts.UnixMilli()
		}
	}
	return 0
}

func extractWebDAVBaseName(rawHref string) (string, bool) {
	trimmed := strings.TrimSpace(rawHref)
	if trimmed == "" || strings.HasSuffix(trimmed, "/") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return "", false
		}
		trimmed = u.Path
	}
	unescaped, err := url.PathUnescape(trimmed)
	if err == nil {
		trimmed = unescaped
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if trimmed == "" {
		return "", false
	}
	return path.Base(trimmed), true
}

func webdavListFiles(ctx context.Context, baseURL, dir, username, password string) ([]webdavFileView, error) {
	target := webdavDirURL(baseURL, dir)
	code, data, err := webdavDo(ctx, "PROPFIND", target, username, password, "application/xml; charset=utf-8", map[string]string{"Depth": "1"}, []byte(webdavPropfindBody))
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return []webdavFileView{}, nil
	}
	if code != http.StatusMultiStatus && (code < 200 || code > 299) {
		return nil, webdavStatusError(code, "读取目录失败")
	}
	var ms webdavMultiStatus
	if err := xml.Unmarshal(data, &ms); err != nil {
		return nil, fmt.Errorf("解析 WebDAV 目录响应失败：%v", err)
	}
	seen := make(map[string]bool)
	files := make([]webdavFileView, 0, len(ms.Responses))
	for _, r := range ms.Responses {
		isDir := false
		var modRaw, sizeRaw string
		for _, ps := range r.PropStats {
			if ps.Prop.ResourceType != nil && ps.Prop.ResourceType.Collection != nil {
				isDir = true
			}
			if ps.Prop.LastModified != "" {
				modRaw = ps.Prop.LastModified
			}
			if ps.Prop.ContentLength != "" {
				sizeRaw = ps.Prop.ContentLength
			}
		}
		if isDir {
			continue
		}
		name, ok := extractWebDAVBaseName(r.Href)
		if !ok || !isWebDAVBackupFileName(name) || seen[name] {
			continue
		}
		seen[name] = true
		size, _ := strconv.ParseInt(strings.TrimSpace(sizeRaw), 10, 64)
		files = append(files, webdavFileView{
			Name:       name,
			ModifiedAt: parseWebDAVModTime(modRaw, name),
			Size:       size,
		})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].ModifiedAt != files[j].ModifiedAt {
			return files[i].ModifiedAt > files[j].ModifiedAt
		}
		return files[i].Name > files[j].Name
	})
	return files, nil
}

func nextWebDAVBackupFileName(now time.Time, lastFile, ext string) string {
	if ext != ".json.age" {
		ext = ".json"
	}
	ts := now.Local().Format("20060102-150405")
	base := webdavFilePrefix + ts
	name := base + ext
	if !strings.HasPrefix(lastFile, base) {
		return name
	}
	seq := int(now.UnixMilli() % 1000)
	if strings.HasPrefix(lastFile, base+"-") {
		raw := strings.TrimPrefix(lastFile, base+"-")
		raw = strings.TrimSuffix(raw, ".json.age")
		raw = strings.TrimSuffix(raw, ".json")
		if prev, err := strconv.Atoi(raw); err == nil && prev >= seq {
			seq = prev + 1
		}
	}
	if seq == 0 {
		seq = 1
	}
	return fmt.Sprintf("%s-%03d%s", base, seq, ext)
}

func (h *Handler) webdavBackupContent(cfg map[string]string) ([]byte, string, string, error) {
	backup, err := h.repo.ExportAll()
	if err != nil {
		return nil, "", "", fmt.Errorf("导出备份失败：%v", err)
	}
	mode := webdavEffectiveEncryptMode(cfg)
	recipients := cfg[webdavConfigAgeRecipients]
	password := cfg[webdavConfigEncryptPassword]

	exportedAt := backup.ExportedAt
	backup.ExportedAt = 0
	stable, err := json.Marshal(backup)
	if err != nil {
		return nil, "", "", err
	}
	sumInput := make([]byte, 0, len(stable)+len(mode)+len(recipients)+len(password)+4)
	sumInput = append(sumInput, stable...)
	sumInput = append(sumInput, 0)
	sumInput = append(sumInput, mode...)
	sumInput = append(sumInput, 0)
	sumInput = append(sumInput, recipients...)
	sumInput = append(sumInput, 0)
	sumInput = append(sumInput, password...)
	sum := sha256.Sum256(sumInput)

	backup.ExportedAt = exportedAt
	plain, err := json.Marshal(backup)
	if err != nil {
		return nil, "", "", err
	}
	if len(plain) > gistMaxBackupBytes {
		return nil, "", "", errText("备份超过 20MB，无法上传")
	}
	content, ext, err := encryptBackupBytes(plain, mode, recipients, password)
	if err != nil {
		return nil, "", "", err
	}
	return content, ext, hex.EncodeToString(sum[:]), nil
}

func (h *Handler) webdavUpload(ctx context.Context, force bool) (gistUploadResult, error) {
	webdavMu.Lock()
	defer webdavMu.Unlock()
	cfg := h.gistConfig()
	baseURL, err := normalizeWebDAVURL(cfg[webdavConfigURL])
	if err != nil {
		return gistUploadResult{}, err
	}
	if baseURL == "" {
		return gistUploadResult{}, errText("请先填写 WebDAV 地址")
	}
	dir, err := normalizeWebDAVDir(cfg[webdavConfigDir])
	if err != nil {
		return gistUploadResult{}, err
	}
	nowTime := time.Now()
	now := nowTime.UnixMilli()
	result, err := h.webdavUploadLocked(ctx, cfg, baseURL, dir, force, nowTime)
	fields := map[string]string{webdavConfigLastAt: strconv.FormatInt(now, 10), webdavConfigLastError: ""}
	if err != nil {
		fields[webdavConfigLastError] = truncate(err.Error(), 255)
	}
	_ = h.repo.UpsertConfigs(fields, now)
	return result, err
}

func (h *Handler) webdavUploadLocked(ctx context.Context, cfg map[string]string, baseURL, dir string, force bool, nowTime time.Time) (gistUploadResult, error) {
	content, ext, hash, err := h.webdavBackupContent(cfg)
	if err != nil {
		return gistUploadResult{}, err
	}
	if !force && strings.TrimSpace(cfg[webdavConfigLastUpload]) != "" && hash == cfg[webdavConfigLastHash] {
		return gistUploadResult{Message: "内容没有变化，没有产生新备份"}, nil
	}
	monthKey, usedBytes := webdavMonthUploadedBytes(cfg, nowTime)
	limitMB := webdavMonthlyLimitMBFromConfig(cfg)
	payloadSize := int64(len(content))
	if limitMB > 0 {
		limitBytes := int64(limitMB) * 1024 * 1024
		if usedBytes+payloadSize > limitBytes {
			return gistUploadResult{}, errText(fmt.Sprintf(
				"本月 WebDAV 上传流量已达上限（已用 %s / 上限 %d MB，本次需 %s），已暂停上传直至下月重置",
				formatQuotaMB(usedBytes), limitMB, formatQuotaMB(payloadSize),
			))
		}
	}
	username := cfg[webdavConfigUsername]
	password := cfg[webdavConfigPassword]
	if err := webdavEnsureDir(ctx, baseURL, dir, username, password); err != nil {
		return gistUploadResult{}, err
	}
	fileName := nextWebDAVBackupFileName(nowTime, cfg[webdavConfigLastFile], ext)
	ct := "application/json; charset=utf-8"
	if ext == ".json.age" {
		ct = "application/octet-stream"
	}
	if err := webdavPut(ctx, webdavFileURL(baseURL, dir, fileName), username, password, ct, content); err != nil {
		return gistUploadResult{}, err
	}
	now := nowTime.UnixMilli()
	newMonthBytes := usedBytes + payloadSize
	if err := h.repo.UpsertConfigs(map[string]string{
		webdavConfigLastHash:   hash,
		webdavConfigLastUpload: strconv.FormatInt(now, 10),
		webdavConfigLastFile:   fileName,
		webdavConfigMonthKey:   monthKey,
		webdavConfigMonthBytes: strconv.FormatInt(newMonthBytes, 10),
		webdavConfigLastSize:   strconv.FormatInt(payloadSize, 10),
	}, now); err != nil {
		return gistUploadResult{}, err
	}

	keepCount := webdavKeepCountFromConfig(cfg)
	if keepCount > 0 {
		if files, listErr := webdavListFiles(ctx, baseURL, dir, username, password); listErr != nil {
			log.Printf("webdav list for prune failed: %v", listErr)
		} else {
			var timestamped []webdavFileView
			for _, f := range files {
				if strings.HasPrefix(f.Name, webdavFilePrefix) {
					timestamped = append(timestamped, f)
				}
			}
			for i := keepCount; i < len(timestamped); i++ {
				if delErr := webdavDelete(ctx, webdavFileURL(baseURL, dir, timestamped[i].Name), username, password); delErr != nil {
					log.Printf("webdav prune %s failed: %v", timestamped[i].Name, delErr)
				}
			}
		}
	}
	return gistUploadResult{Uploaded: true, Message: "已上传 " + fileName}, nil
}

func webdavDue(cfg map[string]string, now time.Time) bool {
	hours := gistInt64(cfg, webdavConfigInterval)
	if hours <= 0 || strings.TrimSpace(cfg[webdavConfigURL]) == "" {
		return false
	}
	return now.UnixMilli()-gistInt64(cfg, webdavConfigLastAt) >= hours*int64(time.Hour/time.Millisecond)
}

func (h *Handler) runWebDAVBackupLoop(ctx context.Context) {
	defer h.jobsWG.Done()
	ticker := time.NewTicker(webdavCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !webdavDue(h.gistConfig(), time.Now()) {
			continue
		}
		if _, err := h.webdavUpload(ctx, false); err != nil {
			log.Printf("webdav backup failed: %v", err)
			h.notify(notifyEventBackup, "WebDAV 备份失败", err.Error())
		}
	}
}

type webdavStatusView struct {
	Configured         bool   `json:"configured"`
	URL                string `json:"url"`
	Username           string `json:"username"`
	PasswordSet        bool   `json:"passwordSet"`
	Dir                string `json:"dir"`
	EncryptMode        string `json:"encryptMode"`
	AgeRecipients      string `json:"ageRecipients"`
	EncryptPasswordSet bool   `json:"encryptPasswordSet"`
	Encrypted          bool   `json:"encrypted"`
	IntervalHours      int64  `json:"intervalHours"`
	KeepCount          int    `json:"keepCount"`
	LastAt             int64  `json:"lastAt"`
	LastUpload         int64  `json:"lastUpload"`
	LastFile           string `json:"lastFile"`
	LastError          string `json:"lastError"`
	MonthlyLimitMB     int    `json:"monthlyLimitMb"`
	MonthKey           string `json:"monthKey"`
	MonthUploadedBytes int64  `json:"monthUploadedBytes"`
	LastSize           int64  `json:"lastSize"`
}

func webdavStatus(cfg map[string]string) webdavStatusView {
	rawURL := strings.TrimSpace(cfg[webdavConfigURL])
	dir, err := normalizeWebDAVDir(cfg[webdavConfigDir])
	if err != nil {
		dir = webdavDefaultDir
	}
	encryptMode := webdavEffectiveEncryptMode(cfg)
	monthKey, monthBytes := webdavMonthUploadedBytes(cfg, time.Now())
	return webdavStatusView{
		Configured:         rawURL != "",
		URL:                rawURL,
		Username:           cfg[webdavConfigUsername],
		PasswordSet:        cfg[webdavConfigPassword] != "",
		Dir:                dir,
		EncryptMode:        encryptMode,
		AgeRecipients:      cfg[webdavConfigAgeRecipients],
		EncryptPasswordSet: cfg[webdavConfigEncryptPassword] != "",
		Encrypted:          encryptMode != backupEncryptNone,
		IntervalHours:      gistInt64(cfg, webdavConfigInterval),
		KeepCount:          webdavKeepCountFromConfig(cfg),
		LastAt:             gistInt64(cfg, webdavConfigLastAt),
		LastUpload:         gistInt64(cfg, webdavConfigLastUpload),
		LastFile:           cfg[webdavConfigLastFile],
		LastError:          cfg[webdavConfigLastError],
		MonthlyLimitMB:     webdavMonthlyLimitMBFromConfig(cfg),
		MonthKey:           monthKey,
		MonthUploadedBytes: monthBytes,
		LastSize:           webdavInt64Config(cfg, webdavConfigLastSize),
	}
}

func (h *Handler) webdavBackupStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	response.WriteJSON(w, response.OK(webdavStatus(h.gistConfig())))
}

func (h *Handler) webdavBackupSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		URL                  string `json:"url"`
		ClearConfig          bool   `json:"clearConfig"`
		Username             string `json:"username"`
		Password             string `json:"password"`
		ClearPassword        bool   `json:"clearPassword"`
		Dir                  string `json:"dir"`
		EncryptMode          string `json:"encryptMode"`
		AgeRecipients        string `json:"ageRecipients"`
		EncryptPassword      string `json:"encryptPassword"`
		ClearEncryptPassword bool   `json:"clearEncryptPassword"`
		IntervalHours        int    `json:"intervalHours"`
		KeepCount            int    `json:"keepCount"`
		MonthlyLimitMB       *int   `json:"monthlyLimitMb"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	now := time.Now().UnixMilli()
	if req.ClearConfig {
		fields := map[string]string{
			webdavConfigURL:             "",
			webdavConfigUsername:        "",
			webdavConfigPassword:        "",
			webdavConfigDir:             webdavDefaultDir,
			webdavConfigEncryptMode:     backupEncryptNone,
			webdavConfigAgeRecipients:   "",
			webdavConfigEncryptPassword: "",
			webdavConfigInterval:        "0",
			webdavConfigKeepCount:       strconv.Itoa(webdavDefaultKeepCount),
			webdavConfigMonthlyLimitMB:  strconv.Itoa(webdavDefaultMonthlyLimitMB),
			webdavConfigMonthKey:        "",
			webdavConfigMonthBytes:      "0",
			webdavConfigLastSize:        "0",
			webdavConfigLastAt:          "0",
			webdavConfigLastUpload:      "0",
			webdavConfigLastError:       "",
			webdavConfigLastHash:        "",
			webdavConfigLastFile:        "",
		}
		if err := h.repo.UpsertConfigs(fields, now); err != nil {
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
		response.WriteJSON(w, response.OK(webdavStatus(h.gistConfig())))
		return
	}

	if !gistIntervals[req.IntervalHours] {
		response.WriteJSON(w, response.ErrDefault("自动上传间隔不正确"))
		return
	}
	keepCount := req.KeepCount
	if keepCount == 0 {
		keepCount = webdavDefaultKeepCount
	}
	if keepCount < 1 || keepCount > webdavMaxKeepCount {
		response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("保留份数需在 1–%d 之间", webdavMaxKeepCount)))
		return
	}
	existing := h.gistConfig()
	monthlyLimitMB := webdavMonthlyLimitMBFromConfig(existing)
	if req.MonthlyLimitMB != nil {
		v := *req.MonthlyLimitMB
		if v < 0 || (v > 0 && (v < 10 || v > webdavMaxMonthlyLimitMB)) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("每月流量上限请填写 0（不限）或 10–%d MB", webdavMaxMonthlyLimitMB)))
			return
		}
		monthlyLimitMB = v
	}
	if len(req.URL) > 512 || len(req.Username) > 255 || len(req.Password) > 255 || len(req.EncryptPassword) > 255 || len(req.AgeRecipients) > 32768 {
		response.WriteJSON(w, response.ErrDefault("WebDAV 参数长度超限"))
		return
	}
	dir, err := normalizeWebDAVDir(req.Dir)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	normURL, err := normalizeWebDAVURL(req.URL)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}

	encryptMode := webdavEffectiveEncryptMode(existing)
	if strings.TrimSpace(req.EncryptMode) != "" {
		encryptMode, err = normalizeBackupEncryptMode(req.EncryptMode)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	} else if req.ClearEncryptPassword {
		encryptMode = backupEncryptNone
	} else if req.EncryptPassword != "" {
		encryptMode = backupEncryptAgePassphrase
	}

	effectiveEncryptPass := existing[webdavConfigEncryptPassword]
	if req.ClearEncryptPassword {
		effectiveEncryptPass = ""
	} else if req.EncryptPassword != "" {
		effectiveEncryptPass = req.EncryptPassword
	}

	canonicalRecipients := existing[webdavConfigAgeRecipients]
	if encryptMode == backupEncryptAgePubkey {
		rawRecipients := req.AgeRecipients
		if strings.TrimSpace(rawRecipients) == "" {
			rawRecipients = existing[webdavConfigAgeRecipients]
		}
		recs, normRecs, err := parseAgeRecipients(rawRecipients)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		if len(recs) == 0 {
			response.WriteJSON(w, response.ErrDefault("请至少填写一个有效的 age1... 公钥"))
			return
		}
		canonicalRecipients = strings.Join(normRecs, "\n")
	} else if encryptMode == backupEncryptAgePassphrase && effectiveEncryptPass == "" {
		response.WriteJSON(w, response.ErrDefault("请填写 age 加密口令"))
		return
	}

	effectiveURL := normURL
	if effectiveURL == "" {
		effectiveURL, _ = normalizeWebDAVURL(existing[webdavConfigURL])
	}
	if effectiveURL == "" && req.IntervalHours > 0 {
		response.WriteJSON(w, response.ErrDefault("启用自动上传前请先填写 WebDAV 地址"))
		return
	}
	effectiveUser := strings.TrimSpace(req.Username)
	effectivePass := existing[webdavConfigPassword]
	if req.ClearPassword {
		effectivePass = ""
	} else if req.Password != "" {
		effectivePass = req.Password
	}

	shouldProbe := normURL != "" || (effectiveURL != "" && (effectiveUser != existing[webdavConfigUsername] || req.Password != "" || req.ClearPassword || req.IntervalHours > 0))
	if shouldProbe && effectiveURL != "" {
		if err := webdavProbe(r.Context(), effectiveURL, effectiveUser, effectivePass); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}

	prevDir, _ := normalizeWebDAVDir(existing[webdavConfigDir])
	prevMode := webdavEffectiveEncryptMode(existing)
	fields := map[string]string{
		webdavConfigDir:            dir,
		webdavConfigUsername:       effectiveUser,
		webdavConfigEncryptMode:    encryptMode,
		webdavConfigAgeRecipients:  canonicalRecipients,
		webdavConfigInterval:       strconv.Itoa(req.IntervalHours),
		webdavConfigKeepCount:      strconv.Itoa(keepCount),
		webdavConfigMonthlyLimitMB: strconv.Itoa(monthlyLimitMB),
	}
	if normURL != "" {
		fields[webdavConfigURL] = normURL
	}
	if req.ClearPassword {
		fields[webdavConfigPassword] = ""
	} else if req.Password != "" {
		fields[webdavConfigPassword] = req.Password
	}
	switch {
	case req.ClearEncryptPassword:
		fields[webdavConfigEncryptPassword] = ""
	case req.EncryptPassword != "":
		fields[webdavConfigEncryptPassword] = req.EncryptPassword
	}
	if (normURL != "" && normURL != existing[webdavConfigURL]) ||
		dir != prevDir ||
		encryptMode != prevMode ||
		canonicalRecipients != existing[webdavConfigAgeRecipients] ||
		effectiveEncryptPass != existing[webdavConfigEncryptPassword] {
		fields[webdavConfigLastHash] = ""
	}
	if err := h.repo.UpsertConfigs(fields, now); err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	response.WriteJSON(w, response.OK(webdavStatus(h.gistConfig())))
}

func (h *Handler) webdavBackupUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	result, err := h.webdavUpload(r.Context(), true)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("上传失败："+err.Error()))
		return
	}
	response.WriteJSON(w, response.OK(map[string]interface{}{"result": result, "status": webdavStatus(h.gistConfig())}))
}

func (h *Handler) webdavBackupFiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	cfg := h.gistConfig()
	baseURL, err := normalizeWebDAVURL(cfg[webdavConfigURL])
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if baseURL == "" {
		response.WriteJSON(w, response.ErrDefault("请先配置 WebDAV 地址"))
		return
	}
	dir, err := normalizeWebDAVDir(cfg[webdavConfigDir])
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	files, err := webdavListFiles(r.Context(), baseURL, dir, cfg[webdavConfigUsername], cfg[webdavConfigPassword])
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if len(files) > 30 {
		files = files[:30]
	}
	response.WriteJSON(w, response.OK(files))
}

func (h *Handler) webdavBackupRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		File     string `json:"file"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	req.File = strings.TrimSpace(req.File)
	if !isWebDAVBackupFileName(req.File) {
		response.WriteJSON(w, response.ErrDefault("请选择有效的备份文件"))
		return
	}
	cfg := h.gistConfig()
	baseURL, err := normalizeWebDAVURL(cfg[webdavConfigURL])
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if baseURL == "" {
		response.WriteJSON(w, response.ErrDefault("请先配置 WebDAV 地址"))
		return
	}
	dir, err := normalizeWebDAVDir(cfg[webdavConfigDir])
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	content, err := webdavGet(r.Context(), webdavFileURL(baseURL, dir, req.File), cfg[webdavConfigUsername], cfg[webdavConfigPassword])
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	plain, _, err := openBackupContent(content, req.Password)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	var backup model.BackupData
	if err := json.Unmarshal(plain, &backup); err != nil || backup.Version == "" {
		response.WriteJSON(w, response.ErrDefault("备份数据格式错误"))
		return
	}
	autoBackup, err := h.repo.ExportAll()
	if err != nil {
		response.WriteJSON(w, response.Err(-2, fmt.Sprintf("恢复前自动备份失败: %v", err)))
		return
	}
	result, err := h.repo.Import(&backup, gistBackupTypes)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, fmt.Sprintf("恢复失败: %v", err)))
		return
	}
	h.reconcileAllKernelsAfterImport(result, &backup)
	result.AutoBackup = autoBackup
	response.WriteJSON(w, response.OK(result))
}
