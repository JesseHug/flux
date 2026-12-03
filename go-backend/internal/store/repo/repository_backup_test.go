package repo

import (
	"path/filepath"
	"testing"
	"time"

	"go-backend/internal/security"
	"go-backend/internal/store/model"
)

func TestSeedDataDefaultAdminUsesBcrypt(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "seed.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer r.Close()

	admin, err := r.GetUserByUsername("admin_user")
	if err != nil {
		t.Fatalf("get admin user: %v", err)
	}
	if admin == nil {
		t.Fatal("expected seeded admin user")
	}
	if security.IsLegacyPasswordHash(admin.Pwd) {
		t.Fatalf("seeded admin password is legacy MD5: %q", admin.Pwd)
	}
	if ok, legacy := security.VerifyPassword(admin.Pwd, "admin_user"); !ok || legacy {
		t.Fatalf("VerifyPassword() = (%v,%v), want (true,false)", ok, legacy)
	}
}

func TestBackupRoundTripsTunnelProbeTarget(t *testing.T) {
	source, err := Open(filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatalf("open source repo: %v", err)
	}
	defer source.Close()

	now := time.Now().UnixMilli()
	if err := source.DB().Exec(`
		INSERT INTO tunnel(id, name, traffic_ratio, type, protocol, flow, created_time, updated_time, status, in_ip, inx, probe_target_host, probe_target_port)
		VALUES(20, 'backup-target', 1, 2, 'tls', 1, ?, ?, 1, '', 1, 'speed.example.com', 8443)
	`, now, now).Error; err != nil {
		t.Fatalf("insert source tunnel: %v", err)
	}

	backup, err := source.ExportAll()
	if err != nil {
		t.Fatalf("export backup: %v", err)
	}
	if len(backup.Tunnels) != 1 {
		t.Fatalf("expected one exported tunnel, got %d", len(backup.Tunnels))
	}
	if backup.Tunnels[0].ProbeTargetHost != "speed.example.com" || backup.Tunnels[0].ProbeTargetPort != 8443 {
		t.Fatalf("unexpected exported probe target: %+v", backup.Tunnels[0])
	}

	dest, err := Open(filepath.Join(t.TempDir(), "dest.db"))
	if err != nil {
		t.Fatalf("open dest repo: %v", err)
	}
	defer dest.Close()

	result, err := dest.Import(backup, []string{"tunnels"})
	if err != nil {
		t.Fatalf("import backup: %v", err)
	}
	if result.TunnelsImported != 1 {
		t.Fatalf("expected one imported tunnel, got %d", result.TunnelsImported)
	}

	items, err := dest.ListTunnels()
	if err != nil {
		t.Fatalf("list imported tunnels: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected one imported tunnel item, got %d", len(items))
	}
	if items[0]["probeTargetHost"] != "speed.example.com" || items[0]["probeTargetPort"] != 8443 {
		t.Fatalf("unexpected imported probe target: %+v", items[0])
	}
}

func TestBackupRoundTripsNodeNotificationOverrides(t *testing.T) {
	source, err := Open(filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	const overrides = `{"latency_bad":false,"node_offline":true}`
	node := model.Node{Name: "custom-notify", Secret: "secret", ServerIP: "198.51.100.1", NotifyEvents: overrides}
	if err := source.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	backup, err := source.ExportAll()
	if err != nil || len(backup.Nodes) != 1 || backup.Nodes[0].NotifyEvents == nil || *backup.Nodes[0].NotifyEvents != overrides {
		t.Fatalf("exported nodes = %+v, %v", backup, err)
	}
	dest, err := Open(filepath.Join(t.TempDir(), "dest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	for i := 0; i < 2; i++ {
		if _, err := dest.Import(backup, []string{"nodes"}); err != nil {
			t.Fatal(err)
		}
		got, err := dest.GetNodeByID(node.ID)
		if err != nil || got == nil || got.NotifyEvents != overrides {
			t.Fatalf("import %d: node = %+v, %v", i, got, err)
		}
		// Importing over an existing record must restore the saved preferences too.
		if err := dest.DB().Model(&model.Node{}).Where("id = ?", node.ID).Update("notify_events", "").Error; err != nil {
			t.Fatal(err)
		}
	}
	// Backups made before per-server notifications keep the saved overrides.
	if err := dest.DB().Model(&model.Node{}).Where("id = ?", node.ID).Update("notify_events", overrides).Error; err != nil {
		t.Fatal(err)
	}
	backup.Nodes[0].NotifyEvents = nil
	if _, err := dest.Import(backup, []string{"nodes"}); err != nil {
		t.Fatal(err)
	}
	if got, err := dest.GetNodeByID(node.ID); err != nil || got == nil || got.NotifyEvents != overrides {
		t.Fatalf("legacy import: node = %+v, %v", got, err)
	}
}

func TestExportAllOmitsSensitiveConfigs(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "export.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer r.Close()

	seedConfig(t, r, "app_name", "FLUX")
	seedConfig(t, r, "app_logo", "logo")
	seedConfig(t, r, "app_favicon", "favicon")
	seedConfig(t, r, "app_bg_image", "bg")
	seedConfig(t, r, "cloudflare_site_key", "site-key")
	seedConfig(t, r, "jwt_secret", "jwt-secret")
	seedConfig(t, r, "gist_token", "gist-secret")
	seedConfig(t, r, "gist_password", "gist-pass")
	seedConfig(t, r, "gist_id", "gist-id")
	seedConfig(t, r, "node_sub_token", "node-sub-secret")
	seedConfig(t, r, "cloudflare_secret_key", "cloudflare-secret")

	for _, tc := range []struct {
		name   string
		export func() (*model.BackupData, error)
	}{
		{name: "ExportAll", export: r.ExportAll},
		{name: "ExportPartial", export: func() (*model.BackupData, error) { return r.ExportPartial([]string{"configs"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backup, err := tc.export()
			if err != nil {
				t.Fatalf("export backup: %v", err)
			}
			if backup.Configs["app_name"] != "FLUX" {
				t.Fatalf("expected public config in export, got %+v", backup.Configs)
			}
			if backup.Configs["cloudflare_site_key"] != "site-key" {
				t.Fatalf("expected public config in export, got %+v", backup.Configs)
			}
			for _, key := range []string{"jwt_secret", "gist_token", "gist_password", "gist_id", "node_sub_token", "cloudflare_secret_key"} {
				if _, ok := backup.Configs[key]; ok {
					t.Fatalf("expected %s to be omitted from export, got %+v", key, backup.Configs)
				}
			}
		})
	}
}

func TestImportIgnoresSensitiveConfigs(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "import.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer r.Close()

	seedConfig(t, r, "app_name", "before")
	seedConfig(t, r, "jwt_secret", "jwt-before")
	seedConfig(t, r, "gist_token", "gist-before")
	seedConfig(t, r, "gist_password", "gist-pass-before")
	seedConfig(t, r, "gist_id", "gist-id-before")
	seedConfig(t, r, "node_sub_token", "sub-before")
	seedConfig(t, r, "cloudflare_secret_key", "cloudflare-before")

	backup := &model.BackupData{Configs: map[string]string{
		"app_name":              "after",
		"jwt_secret":            "jwt-after",
		"gist_token":            "gist-after",
		"gist_password":         "gist-pass-after",
		"gist_id":               "gist-id-after",
		"node_sub_token":        "sub-after",
		"cloudflare_secret_key": "cloudflare-after",
	}}

	result, err := r.Import(backup, []string{"configs"})
	if err != nil {
		t.Fatalf("import backup: %v", err)
	}
	if result.ConfigsImported != 1 {
		t.Fatalf("expected one imported config, got %d", result.ConfigsImported)
	}

	assertConfigValue(t, r, "app_name", "after")
	assertConfigValue(t, r, "jwt_secret", "jwt-before")
	assertConfigValue(t, r, "gist_token", "gist-before")
	assertConfigValue(t, r, "gist_password", "gist-pass-before")
	assertConfigValue(t, r, "gist_id", "gist-id-before")
	assertConfigValue(t, r, "node_sub_token", "sub-before")
	assertConfigValue(t, r, "cloudflare_secret_key", "cloudflare-before")
}

func TestImportUsersDoesNotStoreLegacyMD5Passwords(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "legacy-user-import.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer r.Close()

	now := time.Now().UnixMilli()
	backup := &model.BackupData{
		Version: "1.0",
		Users: []model.UserBackup{{
			ID:            55,
			User:          "legacy-import-user",
			Pwd:           "3c85cdebade1c51cf64ca9f3c09d182d",
			RoleID:        1,
			ExpTime:       2727251700000,
			Flow:          99999,
			InFlow:        0,
			OutFlow:       0,
			FlowResetTime: 1,
			Num:           99999,
			CreatedTime:   now,
			UpdatedTime:   now,
			Status:        1,
		}},
	}

	result, err := r.Import(backup, []string{"users"})
	if err != nil {
		t.Fatalf("Import() error = %v", err)
	}
	if result.UsersImported != 1 {
		t.Fatalf("UsersImported = %d, want 1", result.UsersImported)
	}

	user, err := r.GetUserByUsername("legacy-import-user")
	if err != nil {
		t.Fatalf("get imported user: %v", err)
	}
	if user == nil {
		t.Fatal("expected imported user")
	}
	if security.IsLegacyPasswordHash(user.Pwd) {
		t.Fatalf("imported password remained legacy MD5: %q", user.Pwd)
	}
	if ok, _ := security.VerifyPassword(user.Pwd, "admin_user"); ok {
		t.Fatal("legacy imported password should not remain usable")
	}
	if user.Status != 0 {
		t.Fatalf("legacy imported user status = %d, want disabled status 0", user.Status)
	}
	if user.PasswordChangedAt <= 0 {
		t.Fatalf("PasswordChangedAt = %d, want import revocation timestamp", user.PasswordChangedAt)
	}
}

func seedConfig(t *testing.T, r *Repository, name, value string) {
	t.Helper()
	if err := r.DB().Exec(`
		INSERT INTO vite_config(name, value, time)
		VALUES(?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET value = excluded.value, time = excluded.time
	`, name, value, time.Now().UnixMilli()).Error; err != nil {
		t.Fatalf("seed config %s: %v", name, err)
	}
}

func assertConfigValue(t *testing.T, r *Repository, name, want string) {
	t.Helper()
	cfg, err := r.GetConfigByName(name)
	if err != nil {
		t.Fatalf("get config %s: %v", name, err)
	}
	if cfg == nil || cfg.Value != want {
		t.Fatalf("expected config %s=%q, got %+v", name, want, cfg)
	}
}

func TestSeedDataRenamesDefaultAppName(t *testing.T) {
	for old, want := range map[string]string{"FLVX": "FLUX", "FLYX": "FLUX", "flux": "FLUX", "My Panel": "My Panel"} {
		path := filepath.Join(t.TempDir(), "rename.db")
		r, err := Open(path)
		if err != nil {
			t.Fatalf("open repo: %v", err)
		}
		seedConfig(t, r, "app_name", old)
		r.Close()

		// Reopening runs the seed again, as a panel upgrade does.
		r, err = Open(path)
		if err != nil {
			t.Fatalf("reopen repo: %v", err)
		}
		cfg, err := r.GetConfigByName("app_name")
		r.Close()
		if err != nil || cfg == nil || cfg.Value != want {
			t.Fatalf("app_name %q became %v (%v), want %q", old, cfg, err, want)
		}
	}
}

func TestBackupRoundTripsNodeSSHForwardAndUserFields(t *testing.T) {
	source, err := Open(filepath.Join(t.TempDir(), "full-src.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()

	now := time.Now().UnixMilli()
	if err := source.DB().Exec(`
		INSERT INTO user(id, user, pwd, role_id, exp_time, flow, in_flow, out_flow, flow_reset_time, num, max_conn, created_time, status)
		VALUES(10, 'u10', 'pw10', 1, 0, 100, 0, 0, 1, 5, 17, ?, 1)
	`, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := source.DB().Exec(`
		INSERT INTO node(id, name, secret, server_ip, extra_ips, port, created_time, status, forward_mode)
		VALUES(20, 'nft-node', 'sec20', '203.0.113.20', '198.51.100.2,198.51.100.3', '1000-2000', ?, 1, 'nftables')
	`, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := source.UpsertNodeSSHConfig(20, NftSSHConfigInput{
		Host: "203.0.113.20", Port: 2222, Username: "ops", AuthType: "password", Password: "ssh-secret", SudoMode: "sudo",
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := source.DB().Exec(`
		INSERT INTO tunnel(id, name, traffic_ratio, type, protocol, flow, created_time, updated_time, status, inx)
		VALUES(30, 't30', 1, 2, 'tls', 1, ?, ?, 1, 1)
	`, now, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := source.DB().Exec(`
		INSERT INTO chain_tunnel(id, tunnel_id, chain_type, node_id, port, strategy, inx, protocol, connect_ip)
		VALUES(31, 30, '2', 20, 443, 'round', 1, 'tls', '198.51.100.99')
	`).Error; err != nil {
		t.Fatal(err)
	}
	if err := source.DB().Exec(`
		INSERT INTO forward(id, user_id, user_name, name, tunnel_id, remote_addr, strategy, in_flow, out_flow, created_time, updated_time, status, inx, max_conn)
		VALUES(40, 10, 'u10', 'f40', 30, '1.1.1.1:443', 'fifo', 0, 0, ?, ?, 1, 1, 42)
	`, now, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := source.DB().Exec(`
		INSERT INTO forward_port(forward_id, node_id, port, in_ip)
		VALUES(40, 20, 1500, '198.51.100.2')
	`).Error; err != nil {
		t.Fatal(err)
	}

	backup, err := source.ExportAll()
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	dest, err := Open(filepath.Join(t.TempDir(), "full-dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()

	if _, err := dest.Import(backup, []string{"users", "nodes", "tunnels", "forwards"}); err != nil {
		t.Fatalf("import: %v", err)
	}

	gotNode, err := dest.GetNodeByID(20)
	if err != nil || gotNode == nil || gotNode.ExtraIPs.String != "198.51.100.2,198.51.100.3" || gotNode.ForwardMode != "nftables" {
		t.Fatalf("restored node mismatch: %+v err=%v", gotNode, err)
	}
	gotSSH, err := dest.GetNodeSSHConfig(20)
	if err != nil || gotSSH == nil || gotSSH.Host != "203.0.113.20" || gotSSH.Port != 2222 || gotSSH.Password.String != "ssh-secret" || gotSSH.SudoMode != "sudo" {
		t.Fatalf("restored ssh config mismatch: %+v err=%v", gotSSH, err)
	}
	gotUser, err := dest.GetUserByID(10)
	if err != nil || gotUser == nil || gotUser.MaxConn != 17 {
		t.Fatalf("restored user mismatch: %+v err=%v", gotUser, err)
	}
	var ct model.ChainTunnel
	if err := dest.DB().First(&ct, 31).Error; err != nil || ct.ConnectIP.String != "198.51.100.99" {
		t.Fatalf("restored chain tunnel mismatch: %+v err=%v", ct, err)
	}
	var fwd model.Forward
	if err := dest.DB().First(&fwd, 40).Error; err != nil || fwd.MaxConn != 42 {
		t.Fatalf("restored forward mismatch: %+v err=%v", fwd, err)
	}
	var fp model.ForwardPort
	if err := dest.DB().Where("forward_id = ?", 40).First(&fp).Error; err != nil || fp.InIP.String != "198.51.100.2" {
		t.Fatalf("restored forward_port mismatch: %+v err=%v", fp, err)
	}
}
