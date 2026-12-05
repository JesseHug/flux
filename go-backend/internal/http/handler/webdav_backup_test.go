package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"go-backend/internal/http/response"
	"go-backend/internal/store/repo"
)

type mockWebDAVServer struct {
	mu       sync.Mutex
	user     string
	pass     string
	dirs     map[string]bool
	files    map[string]mockWebDAVFile
	mkcols   []string
	deletes  []string
	nextTime time.Time
}

type mockWebDAVFile struct {
	data    []byte
	modTime time.Time
}

func newMockWebDAVServer(t *testing.T, user, pass string) (*httptest.Server, *mockWebDAVServer) {
	t.Helper()
	m := &mockWebDAVServer{
		user:     user,
		pass:     pass,
		dirs:     map[string]bool{"/dav": true},
		files:    map[string]mockWebDAVFile{},
		nextTime: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != m.user || p != m.pass {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()

		cleanPath := path.Clean(r.URL.Path)
		switch r.Method {
		case "PROPFIND":
			if !m.dirs[cleanPath] {
				if _, exists := m.files[cleanPath]; !exists {
					w.WriteHeader(http.StatusNotFound)
					return
				}
			}
			depth := r.Header.Get("Depth")
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			var b strings.Builder
			b.WriteString(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:">`)
			b.WriteString(`<d:response><d:href>` + r.URL.Path + `</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
			if depth == "1" {
				var keys []string
				prefix := strings.TrimRight(cleanPath, "/") + "/"
				for fp := range m.files {
					if strings.HasPrefix(fp, prefix) && !strings.Contains(strings.TrimPrefix(fp, prefix), "/") {
						keys = append(keys, fp)
					}
				}
				sort.Strings(keys)
				for _, fp := range keys {
					f := m.files[fp]
					fmt.Fprintf(&b, `<d:response><d:href>%s</d:href><d:propstat><d:prop><d:getlastmodified>%s</d:getlastmodified><d:getcontentlength>%d</d:getcontentlength><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`,
						fp, f.modTime.UTC().Format(http.TimeFormat), len(f.data))
				}
			}
			b.WriteString(`</d:multistatus>`)
			_, _ = io.WriteString(w, b.String())

		case "MKCOL":
			m.mkcols = append(m.mkcols, cleanPath)
			if m.dirs[cleanPath] {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			parent := path.Dir(cleanPath)
			if !m.dirs[parent] {
				w.WriteHeader(http.StatusConflict)
				return
			}
			m.dirs[cleanPath] = true
			w.WriteHeader(http.StatusCreated)

		case http.MethodPut:
			parent := path.Dir(cleanPath)
			if !m.dirs[parent] {
				w.WriteHeader(http.StatusConflict)
				return
			}
			body, _ := io.ReadAll(r.Body)
			m.nextTime = m.nextTime.Add(time.Minute)
			m.files[cleanPath] = mockWebDAVFile{data: body, modTime: m.nextTime}
			w.WriteHeader(http.StatusCreated)

		case http.MethodGet:
			f, exists := m.files[cleanPath]
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(f.data)

		case http.MethodDelete:
			m.deletes = append(m.deletes, cleanPath)
			if _, exists := m.files[cleanPath]; !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(m.files, cleanPath)
			w.WriteHeader(http.StatusNoContent)

		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, m
}

func TestWebDAVDue(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	ms := func(d time.Duration) string { return strconv.FormatInt(now.Add(-d).UnixMilli(), 10) }
	for _, tc := range []struct {
		cfg  map[string]string
		want bool
	}{
		{map[string]string{webdavConfigInterval: "24"}, false},
		{map[string]string{webdavConfigURL: "https://dav.example.com/dav", webdavConfigInterval: "0"}, false},
		{map[string]string{webdavConfigURL: "https://dav.example.com/dav", webdavConfigInterval: "24"}, true},
		{map[string]string{webdavConfigURL: "https://dav.example.com/dav", webdavConfigInterval: "24", webdavConfigLastAt: ms(23 * time.Hour)}, false},
		{map[string]string{webdavConfigURL: "https://dav.example.com/dav", webdavConfigInterval: "24", webdavConfigLastAt: ms(24 * time.Hour)}, true},
		{map[string]string{webdavConfigURL: "https://dav.example.com/dav", webdavConfigInterval: "6", webdavConfigLastAt: ms(7 * time.Hour)}, true},
	} {
		if got := webdavDue(tc.cfg, now); got != tc.want {
			t.Errorf("%v: got %v want %v", tc.cfg, got, tc.want)
		}
	}
}

func TestWebDAVBackupSaveUploadPruneAndRestore(t *testing.T) {
	prevWF := ageScryptWorkFactor
	ageScryptWorkFactor = 12
	t.Cleanup(func() { ageScryptWorkFactor = prevWF })

	r, err := repo.Open(t.TempDir() + "/webdav.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	srv, dav := newMockWebDAVServer(t, "alice", "app-secret")

	call := func(fn http.HandlerFunc, body string) response.R {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		var out response.R
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
		}
		return out
	}

	// Bad credentials must be refused.
	if bad := call(h.webdavBackupSave, fmt.Sprintf(
		`{"url":"%s/dav","username":"alice","password":"wrong","dir":"flux-backup/prod","intervalHours":24,"keepCount":2}`, srv.URL,
	)); bad.Code == 0 {
		t.Fatalf("expected bad WebDAV credentials to fail: %+v", bad)
	}

	// Invalid dir traversal or invalid URL must be refused.
	if bad := call(h.webdavBackupSave, fmt.Sprintf(
		`{"url":"%s/dav","username":"alice","password":"app-secret","dir":"../escape","intervalHours":24,"keepCount":2}`, srv.URL,
	)); bad.Code == 0 {
		t.Fatalf("expected path traversal dir to fail: %+v", bad)
	}

	// Save valid config with encryption and keepCount=2.
	saved := call(h.webdavBackupSave, fmt.Sprintf(
		`{"url":"%s/dav","username":"alice","password":"app-secret","dir":"flux-backup/prod","encryptPassword":"enc-pw","intervalHours":24,"keepCount":2}`, srv.URL,
	))
	if saved.Code != 0 {
		t.Fatalf("save failed: %+v", saved)
	}
	status := call(h.webdavBackupStatus, `{}`)
	statusJSON, _ := json.Marshal(status.Data)
	if !strings.Contains(string(statusJSON), `"passwordSet":true`) ||
		strings.Contains(string(statusJSON), "app-secret") ||
		strings.Contains(string(statusJSON), "enc-pw") {
		t.Fatalf("status leaked secret or missed passwordSet: %s", statusJSON)
	}

	// Seed a marker config entry that will be included in backups.
	if err := r.UpsertConfigs(map[string]string{"app_name": "BeforeRestore"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// First auto-upload creates directories and uploads snapshot #1.
	res1, err := h.webdavUpload(context.Background(), false)
	if err != nil || !res1.Uploaded {
		t.Fatalf("upload #1: res=%+v err=%v", res1, err)
	}

	// Unchanged auto-upload is skipped without creating a second file.
	resSkip, err := h.webdavUpload(context.Background(), false)
	if err != nil || resSkip.Uploaded {
		t.Fatalf("expected unchanged skip, got res=%+v err=%v", resSkip, err)
	}

	// Change DB and upload #2 & #3 -> oldest of 3 must be pruned because keepCount=2.
	if err := r.UpsertConfigs(map[string]string{"app_name": "SnapshotTwo"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if res2, err := h.webdavUpload(context.Background(), false); err != nil || !res2.Uploaded {
		t.Fatalf("upload #2: res=%+v err=%v", res2, err)
	}

	if err := r.UpsertConfigs(map[string]string{"app_name": "SnapshotThree"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if res3, err := h.webdavUpload(context.Background(), true); err != nil || !res3.Uploaded {
		t.Fatalf("upload #3: res=%+v err=%v", res3, err)
	}

	dav.mu.Lock()
	fileCount := len(dav.files)
	deleteCount := len(dav.deletes)
	dav.mu.Unlock()
	if fileCount != 2 || deleteCount != 1 {
		t.Fatalf("expected retention keepCount=2 (1 delete), got files=%d deletes=%d", fileCount, deleteCount)
	}

	// List files -> newest first, 2 items.
	listed := call(h.webdavBackupFiles, `{}`)
	if listed.Code != 0 {
		t.Fatalf("list files failed: %+v", listed)
	}
	var files []webdavFileView
	rawFiles, _ := json.Marshal(listed.Data)
	if err := json.Unmarshal(rawFiles, &files); err != nil || len(files) != 2 {
		t.Fatalf("expected 2 listed files, got %s err=%v", rawFiles, err)
	}
	if files[0].ModifiedAt < files[1].ModifiedAt {
		t.Fatalf("expected newest file first: %+v", files)
	}

	// Mutate DB after backups, then verify restore checks & behavior.
	if err := r.UpsertConfigs(map[string]string{"app_name": "Mutated"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// Path traversal filename rejected.
	if bad := call(h.webdavBackupRestore, `{"file":"../evil.json","password":"enc-pw"}`); bad.Code == 0 {
		t.Fatalf("path traversal must be rejected: %+v", bad)
	}
	// Wrong password rejected.
	if bad := call(h.webdavBackupRestore, fmt.Sprintf(`{"file":%q,"password":"wrong"}`, files[1].Name)); bad.Code == 0 {
		t.Fatalf("wrong decrypt password must fail: %+v", bad)
	}

	// Restore SnapshotTwo (files[1], the older retained file of [SnapshotThree, SnapshotTwo]).
	restored := call(h.webdavBackupRestore, fmt.Sprintf(`{"file":%q,"password":"enc-pw"}`, files[1].Name))
	if restored.Code != 0 {
		t.Fatalf("restore failed: %+v", restored)
	}
	cfg, err := r.GetConfigByName("app_name")
	if err != nil || cfg == nil || cfg.Value != "SnapshotTwo" {
		t.Fatalf("expected app_name restored to SnapshotTwo, got %+v err=%v", cfg, err)
	}
	// WebDAV credentials must survive restore.
	if davCfg, err := r.GetConfigByName(webdavConfigURL); err != nil || davCfg == nil || davCfg.Value == "" {
		t.Fatalf("webdav config lost after restore: %+v err=%v", davCfg, err)
	}
}

func TestWebDAVBackupAgePublicKeyUploadAndRestore(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/webdav-age.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	srv, dav := newMockWebDAVServer(t, "alice", "app-secret")

	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}

	call := func(fn http.HandlerFunc, body string) response.R {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		var out response.R
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
		}
		return out
	}

	if bad := call(h.webdavBackupSave, fmt.Sprintf(
		`{"url":"%s/dav","username":"alice","password":"app-secret","dir":"flux-backup","encryptMode":"age_pubkey","ageRecipients":"not-an-age-key","intervalHours":24,"keepCount":7}`, srv.URL,
	)); bad.Code == 0 {
		t.Fatalf("invalid age public key must be rejected: %+v", bad)
	}

	if ok := call(h.webdavBackupSave, fmt.Sprintf(
		`{"url":"%s/dav","username":"alice","password":"app-secret","dir":"flux-backup","encryptMode":"age_pubkey","ageRecipients":%q,"intervalHours":24,"keepCount":7}`, srv.URL, id.Recipient().String(),
	)); ok.Code != 0 {
		t.Fatalf("save age_pubkey config failed: %+v", ok)
	}

	if err := r.UpsertConfigs(map[string]string{"app_name": "AgePubkeyNode"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	upRes, err := h.webdavUpload(context.Background(), false)
	if err != nil || !upRes.Uploaded {
		t.Fatalf("age_pubkey upload failed: res=%+v err=%v", upRes, err)
	}

	var uploadedName string
	dav.mu.Lock()
	for fp, f := range dav.files {
		uploadedName = path.Base(fp)
		if !strings.HasSuffix(uploadedName, ".json.age") || !isAgePayload(f.data) {
			dav.mu.Unlock()
			t.Fatalf("expected .json.age age payload on WebDAV, got %q", uploadedName)
		}
	}
	dav.mu.Unlock()

	listed := call(h.webdavBackupFiles, `{}`)
	if listed.Code != 0 || !strings.Contains(fmt.Sprintf("%v", listed.Data), uploadedName) {
		t.Fatalf("listed files did not contain %q: %+v", uploadedName, listed)
	}

	if err := r.UpsertConfigs(map[string]string{"app_name": "ChangedBeforeRestore"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if bad := call(h.webdavBackupRestore, fmt.Sprintf(`{"file":%q,"password":"wrong-secret"}`, uploadedName)); bad.Code == 0 {
		t.Fatalf("wrong secret must fail restore: %+v", bad)
	}
	if ok := call(h.webdavBackupRestore, fmt.Sprintf(`{"file":%q,"password":%q}`, uploadedName, id.String())); ok.Code != 0 {
		t.Fatalf("restore with AGE-SECRET-KEY failed: %+v", ok)
	}
	cfg, _ := r.GetConfigByName("app_name")
	if cfg == nil || cfg.Value != "AgePubkeyNode" {
		t.Fatalf("expected AgePubkeyNode restored, got %+v", cfg)
	}
	if davMode, _ := r.GetConfigByName(webdavConfigEncryptMode); davMode == nil || davMode.Value != backupEncryptAgePubkey {
		t.Fatalf("webdav encrypt mode lost after restore: %+v", davMode)
	}
}

func TestWebDAVMonthlyUploadQuotaAndRollover(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/webdav-quota.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	srv, dav := newMockWebDAVServer(t, "alice", "app-secret")

	call := func(fn http.HandlerFunc, body string) response.R {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		var out response.R
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
		}
		return out
	}

	// Default monthlyLimitMb is 500 before anything is explicitly saved.
	initStatus := call(h.webdavBackupStatus, `{}`)
	initRaw, _ := json.Marshal(initStatus.Data)
	var st webdavStatusView
	if err := json.Unmarshal(initRaw, &st); err != nil || st.MonthlyLimitMB != 500 {
		t.Fatalf("expected default monthlyLimitMb=500, got %s err=%v", initRaw, err)
	}

	// Invalid monthlyLimitMb rejected.
	for _, badVal := range []int{-1, 5, 200000} {
		if bad := call(h.webdavBackupSave, fmt.Sprintf(
			`{"url":"%s/dav","username":"alice","password":"app-secret","dir":"flux-backup","encryptMode":"none","intervalHours":24,"keepCount":7,"monthlyLimitMb":%d}`,
			srv.URL, badVal,
		)); bad.Code == 0 {
			t.Fatalf("expected invalid monthlyLimitMb=%d to fail: %+v", badVal, bad)
		}
	}

	// Save with 10 MB monthly limit and no encryption -> produces compact .json.
	if ok := call(h.webdavBackupSave, fmt.Sprintf(
		`{"url":"%s/dav","username":"alice","password":"app-secret","dir":"flux-backup","encryptMode":"none","intervalHours":24,"keepCount":7,"monthlyLimitMb":10}`,
		srv.URL,
	)); ok.Code != 0 {
		t.Fatalf("save 10MB quota config failed: %+v", ok)
	}

	if err := r.UpsertConfigs(map[string]string{"app_name": "CompactWebDAV"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	curMonth := webdavCurrentMonthKey(time.Now())
	nearLimit := strconv.FormatInt(10*1024*1024-1, 10)
	if err := r.UpsertConfigs(map[string]string{
		webdavConfigMonthKey:   curMonth,
		webdavConfigMonthBytes: nearLimit,
	}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// Force upload exceeding 10MB limit is blocked BEFORE creating/putting files on WebDAV.
	if _, err := h.webdavUpload(context.Background(), true); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected monthly quota limit error, got %v", err)
	}
	dav.mu.Lock()
	putFiles := len(dav.files)
	dav.mu.Unlock()
	if putFiles != 0 {
		t.Fatalf("expected 0 uploaded files when blocked by quota, got %d", putFiles)
	}

	// Roll over to a previous month -> counter resets and upload succeeds with compact .json!
	prevMonth := time.Now().AddDate(0, -1, 0).Local().Format("2006-01")
	if prevMonth == curMonth {
		prevMonth = "1999-12"
	}
	if err := r.UpsertConfigs(map[string]string{
		webdavConfigMonthKey:   prevMonth,
		webdavConfigMonthBytes: "999999999",
	}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	res, err := h.webdavUpload(context.Background(), true)
	if err != nil || !res.Uploaded {
		t.Fatalf("expected rollover upload to succeed, got res=%+v err=%v", res, err)
	}

	var uploadedName string
	dav.mu.Lock()
	for fp, f := range dav.files {
		uploadedName = path.Base(fp)
		if !strings.HasSuffix(uploadedName, ".json") || !json.Valid(f.data) || strings.Contains(string(f.data), "\n  ") {
			dav.mu.Unlock()
			t.Fatalf("expected compact .json payload on WebDAV, got %q (len=%d)", uploadedName, len(f.data))
		}
	}
	dav.mu.Unlock()

	afterStatus := call(h.webdavBackupStatus, `{}`)
	afterRaw, _ := json.Marshal(afterStatus.Data)
	if err := json.Unmarshal(afterRaw, &st); err != nil {
		t.Fatal(err)
	}
	if st.MonthKey != curMonth || st.LastSize <= 0 || st.MonthUploadedBytes != st.LastSize {
		t.Fatalf("unexpected quota counters after rollover upload: %+v", st)
	}

	// Plain compact .json restores cleanly via webdavBackupRestore without password.
	if err := r.UpsertConfigs(map[string]string{"app_name": "MutatedPlainDav"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if ok := call(h.webdavBackupRestore, fmt.Sprintf(`{"file":%q}`, uploadedName)); ok.Code != 0 {
		t.Fatalf("plain .json webdav restore failed: %+v", ok)
	}
	if cfg, _ := r.GetConfigByName("app_name"); cfg == nil || cfg.Value != "CompactWebDAV" {
		t.Fatalf("expected CompactWebDAV restored from .json, got %+v", cfg)
	}

	// Setting monthlyLimitMb=0 disables quota enforcement.
	if ok := call(h.webdavBackupSave, fmt.Sprintf(
		`{"url":"%s/dav","username":"alice","password":"app-secret","dir":"flux-backup","encryptMode":"none","intervalHours":24,"keepCount":7,"monthlyLimitMb":0}`,
		srv.URL,
	)); ok.Code != 0 {
		t.Fatalf("save unlimited quota config failed: %+v", ok)
	}
	if err := r.UpsertConfigs(map[string]string{
		webdavConfigMonthKey:   curMonth,
		webdavConfigMonthBytes: "999999999",
	}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if resUnlim, err := h.webdavUpload(context.Background(), true); err != nil || !resUnlim.Uploaded {
		t.Fatalf("expected unlimited quota upload to succeed, got res=%+v err=%v", resUnlim, err)
	}
}
