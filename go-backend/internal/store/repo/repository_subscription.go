package repo

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"go-backend/internal/store/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func randomToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// subscriptionCredentials returns a fresh UUID and password for a
// subscription's own credentials.
func subscriptionCredentials() (string, string) {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], randomToken()
}

func defaultNodeGroup(tx *gorm.DB, now int64) (model.NodeGroup, error) {
	var group model.NodeGroup
	res := tx.Order("inx ASC, id ASC").Limit(1).Find(&group)
	if res.Error != nil {
		return group, res.Error
	}
	if res.RowsAffected > 0 {
		return group, nil
	}
	group = model.NodeGroup{
		Name: "全部节点", SourceAll: 1, Options: "{}", Inx: 0, CreatedTime: now, UpdatedTime: now,
	}
	if err := tx.Create(&group).Error; err != nil {
		return group, err
	}
	return group, nil
}

// newDefaultSubscription creates "我的订阅" linked to the default node group.
func newDefaultSubscription(token string, groupID int64, now int64) model.Subscription {
	id, pw := subscriptionCredentials()
	return model.Subscription{
		Name: "我的订阅", Token: token, UUID: id, Password: pw, GroupIDs: FormatGroupIDs([]int64{groupID}),
		Enabled: 1, CreatedTime: now, UpdatedTime: now, TrafficSince: now,
	}
}

// migrateSubscriptions makes sure there is at least one subscription (and one
// node group for it) when the database starts empty.
func migrateSubscriptions(db *gorm.DB, now int64) error {
	var count int64
	if err := db.Model(&model.Subscription{}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		group, err := defaultNodeGroup(tx, now)
		if err != nil {
			return err
		}
		def := newDefaultSubscription(randomToken(), group.ID, now)
		return tx.Create(&def).Error
	})
}

func (r *Repository) ListSubscriptions() ([]model.Subscription, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var out []model.Subscription
	err := r.db.Order("inx ASC, id ASC").Find(&out).Error
	return out, err
}

// ListUserSubscriptions lists the subscriptions assigned to a panel user.
func (r *Repository) ListUserSubscriptions(userID int64) ([]model.Subscription, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var out []model.Subscription
	err := r.db.Where("user_id = ?", userID).Order("inx ASC, id ASC").Find(&out).Error
	return out, err
}

// AssignUserSubscriptions makes ids exactly the subscriptions assigned to
// userID: they move to it (from whoever had them), its others are unassigned.
func (r *Repository) AssignUserSubscriptions(userID int64, ids []int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		clear := tx.Model(&model.Subscription{}).Where("user_id = ?", userID)
		if len(ids) > 0 {
			clear = clear.Where("id NOT IN ?", ids)
		}
		if err := clear.Update("user_id", 0).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		return tx.Model(&model.Subscription{}).Where("id IN ?", ids).Update("user_id", userID).Error
	})
}

// UserNames maps panel user ids to their names.
func (r *Repository) UserNames() (map[int64]string, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	// Separate column names get quoted: user is reserved in PostgreSQL.
	var users []model.User
	if err := r.db.Select("id", "user").Find(&users).Error; err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(users))
	for _, u := range users {
		out[u.ID] = u.User
	}
	return out, nil
}

func (r *Repository) GetSubscription(id int64) (*model.Subscription, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var s model.Subscription
	res := r.db.Where("id = ?", id).Limit(1).Find(&s)
	if res.Error != nil || res.RowsAffected == 0 {
		return nil, res.Error
	}
	return &s, nil
}

func (r *Repository) GetSubscriptionByToken(token string) (*model.Subscription, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var s model.Subscription
	res := r.db.Where("token = ?", token).Limit(1).Find(&s)
	if res.Error != nil || res.RowsAffected == 0 {
		return nil, res.Error
	}
	return &s, nil
}

// DefaultSubscription is the first subscription (the one the old
// single-subscription API refers to), created if none exists.
func (r *Repository) DefaultSubscription(now int64) (*model.Subscription, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var s model.Subscription
	res := r.db.Order("inx ASC, id ASC").Limit(1).Find(&s)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected > 0 {
		return &s, nil
	}
	err := r.db.Transaction(func(tx *gorm.DB) error {
		group, err := defaultNodeGroup(tx, now)
		if err != nil {
			return err
		}
		s = newDefaultSubscription(randomToken(), group.ID, now)
		return tx.Create(&s).Error
	})
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *Repository) SaveSubscription(s *model.Subscription) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	// Traffic columns are only changed by the counter updates, so a save
	// based on a stale read cannot drop traffic counted meanwhile.
	if s.ID == 0 {
		return r.db.Create(s).Error
	}
	// The display order only changes through UpdateSubscriptionOrder.
	return r.db.Omit("upload_bytes", "download_bytes", "traffic_reset_time", "traffic_since", "inx").Save(s).Error
}

// NextSubscriptionInx is the display order that puts a new subscription last.
func (r *Repository) NextSubscriptionInx() (int, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("repository not initialized")
	}
	var max *int
	if err := r.db.Model(&model.Subscription{}).Select("MAX(inx)").Scan(&max).Error; err != nil {
		return 0, err
	}
	if max == nil {
		return 0, nil
	}
	return *max + 1, nil
}

// UpdateSubscriptionOrder sets the subscriptions' display order.
func (r *Repository) UpdateSubscriptionOrder(ids []int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		for i, id := range ids {
			if err := tx.Model(&model.Subscription{}).Where("id = ?", id).Update("inx", i).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repository) DeleteSubscription(id int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("subscription_id = ?", id).Delete(&model.SubscriptionCounter{}).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&model.SubscriptionTraffic{}).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&model.SubscriptionPullLog{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&model.Subscription{}).Error
	})
}

func (r *Repository) UpdateSubscriptionApplied(id int64, active int) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.Subscription{}).Where("id = ?", id).Update("applied_active", active).Error
}

// SubscriptionCounterSample is one cumulative per-user counter of a node.
// Source is "" (default, nftables) or "stats" (kernel StatsService).
type SubscriptionCounterSample struct {
	SubscriptionID int64
	Direction      string // "up" or "down"
	Source         string
	Bytes          int64
}

func subscriptionCounterKeyDir(dir, source string) string {
	if source == "stats" {
		return dir + ":s"
	}
	return dir
}

// ApplySubscriptionCounterSamples adds what each counter grew by since the
// last sample of the same epoch (the whole value after a counter reset) to
// the subscriptions' traffic.
func (r *Repository) ApplySubscriptionCounterSamples(nodeID int64, epoch string, samples []SubscriptionCounterSample, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	if len(samples) == 0 {
		return nil
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		subIDSet := make(map[int64]bool, len(samples))
		subIDs := make([]int64, 0, len(samples))
		for _, s := range samples {
			if s.SubscriptionID > 0 && !subIDSet[s.SubscriptionID] {
				subIDSet[s.SubscriptionID] = true
				subIDs = append(subIDs, s.SubscriptionID)
			}
		}
		exists := make(map[int64]bool, len(subIDs))
		if len(subIDs) > 0 {
			var existingIDs []int64
			if err := tx.Model(&model.Subscription{}).Where("id IN ?", subIDs).Pluck("id", &existingIDs).Error; err != nil {
				return err
			}
			for _, id := range existingIDs {
				exists[id] = true
			}
		}
		var states []model.SubscriptionCounter
		if err := tx.Where("node_id = ?", nodeID).Find(&states).Error; err != nil {
			return err
		}
		type key struct {
			id  int64
			dir string
		}
		prev := make(map[key]model.SubscriptionCounter, len(states))
		for _, st := range states {
			prev[key{st.SubscriptionID, st.Direction}] = st
		}
		up := map[int64]int64{}
		down := map[int64]int64{}
		for _, s := range samples {
			if !exists[s.SubscriptionID] {
				continue
			}
			if s.Bytes < 0 || (s.Direction != "up" && s.Direction != "down") {
				continue
			}
			counterDir := subscriptionCounterKeyDir(s.Direction, s.Source)
			delta := s.Bytes
			old, seen := prev[key{s.SubscriptionID, counterDir}]
			if seen && old.Epoch == epoch {
				if s.Bytes < old.Bytes {
					continue
				}
				delta = s.Bytes - old.Bytes
			}
			if delta > 0 {
				if s.Direction == "up" {
					up[s.SubscriptionID] += delta
				} else {
					down[s.SubscriptionID] += delta
				}
			}
			row := model.SubscriptionCounter{NodeID: nodeID, SubscriptionID: s.SubscriptionID, Direction: counterDir,
				Epoch: epoch, Bytes: s.Bytes, UpdatedTime: now}
			prev[key{s.SubscriptionID, counterDir}] = row
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "node_id"}, {Name: "subscription_id"}, {Name: "direction"}},
				DoUpdates: clause.AssignmentColumns([]string{"epoch", "bytes", "updated_time"}),
			}).Create(&row).Error; err != nil {
				return err
			}
		}
		ids := map[int64]bool{}
		for id := range up {
			ids[id] = true
		}
		for id := range down {
			ids[id] = true
		}
		hour := now - now%int64(15*time.Minute/time.Millisecond)
		var hourly []model.SubscriptionTraffic
		for id := range ids {
			if err := tx.Model(&model.Subscription{}).Where("id = ?", id).Updates(map[string]interface{}{
				"upload_bytes":   gorm.Expr("upload_bytes + ?", up[id]),
				"download_bytes": gorm.Expr("download_bytes + ?", down[id]),
			}).Error; err != nil {
				return err
			}
			hourly = append(hourly, model.SubscriptionTraffic{SubscriptionID: id, Hour: hour, BucketMinutes: 15, UploadBytes: up[id], DownloadBytes: down[id]})
		}
		if len(hourly) == 0 {
			return nil
		}
		// Quarter-hour history aligns with half-hour and quarter-hour time zones.
		return tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "subscription_id"}, {Name: "hour"}},
			DoUpdates: clause.Assignments(map[string]interface{}{
				// The first new bucket can overlap an existing legacy hour.
				"bucket_minutes": gorm.Expr("CASE WHEN subscription_traffic.bucket_minutes > excluded.bucket_minutes THEN subscription_traffic.bucket_minutes ELSE excluded.bucket_minutes END"),
				"upload_bytes":   gorm.Expr("subscription_traffic.upload_bytes + excluded.upload_bytes"),
				"download_bytes": gorm.Expr("subscription_traffic.download_bytes + excluded.download_bytes"),
			}),
		}).Create(&hourly).Error
	})
}

// ListSubscriptionTraffic returns a subscription's aggregates from fromMs on,
// oldest first.
func (r *Repository) ListSubscriptionTraffic(id, fromMs int64) ([]model.SubscriptionTraffic, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var out []model.SubscriptionTraffic
	err := r.db.Where("subscription_id = ? AND hour >= ?", id, fromMs).Order("hour ASC").Find(&out).Error
	return out, err
}

// PurgeSubscriptionTraffic drops the hours before beforeMs.
func (r *Repository) PurgeSubscriptionTraffic(beforeMs int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Where("hour < ?", beforeMs).Delete(&model.SubscriptionTraffic{}).Error
}

// ResetSubscriptionTraffic zeroes a subscription's traffic.
func (r *Repository) ResetSubscriptionTraffic(id int64, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.Subscription{}).Where("id = ?", id).Updates(map[string]interface{}{
		"upload_bytes": 0, "download_bytes": 0, "traffic_reset_time": now, "traffic_since": now,
	}).Error
}

// MarkSubscriptionResetTime records when the traffic was last reset.
func (r *Repository) MarkSubscriptionResetTime(id int64, at int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.Subscription{}).Where("id = ?", id).Update("traffic_reset_time", at).Error
}

// SetSubscriptionIPSuspendedUntil updates the temporary IP-overlimit suspension
// deadline (unix ms; 0 clears suspension).
func (r *Repository) SetSubscriptionIPSuspendedUntil(id int64, untilMs, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.Subscription{}).Where("id = ?", id).Updates(map[string]interface{}{
		"ip_suspended_until": untilMs,
		"updated_time":       now,
	}).Error
}

// RecordSubscriptionPull inserts one pull log entry and prunes expired or excess rows.
func (r *Repository) RecordSubscriptionPull(entry *model.SubscriptionPullLog, keepPerSub int, maxAgeMs int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	if entry == nil || entry.SubscriptionID <= 0 {
		return nil
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(entry).Error; err != nil {
			return err
		}
		if maxAgeMs > 0 && entry.CreatedTime > maxAgeMs {
			cutoff := entry.CreatedTime - maxAgeMs
			if err := tx.Where("subscription_id = ? AND created_time < ?", entry.SubscriptionID, cutoff).
				Delete(&model.SubscriptionPullLog{}).Error; err != nil {
				return err
			}
		}
		if keepPerSub > 0 {
			var dropIDs []int64
			if err := tx.Model(&model.SubscriptionPullLog{}).
				Where("subscription_id = ?", entry.SubscriptionID).
				Order("created_time DESC, id DESC").
				Offset(keepPerSub).
				Limit(500).
				Pluck("id", &dropIDs).Error; err != nil {
				return err
			}
			if len(dropIDs) > 0 {
				if err := tx.Where("id IN ?", dropIDs).Delete(&model.SubscriptionPullLog{}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ListSubscriptionPullLogs returns the latest pull log entries for one subscription, newest first.
func (r *Repository) ListSubscriptionPullLogs(subID int64, limit int) ([]model.SubscriptionPullLog, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []model.SubscriptionPullLog
	err := r.db.Where("subscription_id = ?", subID).
		Order("created_time DESC, id DESC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// ListRecentSubscriptionPullIPs returns distinct allowed client IPs that pulled
// subID at or after sinceMs.
func (r *Repository) ListRecentSubscriptionPullIPs(subID int64, sinceMs int64) ([]string, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var ips []string
	err := r.db.Model(&model.SubscriptionPullLog{}).
		Distinct("ip").
		Where("subscription_id = ? AND blocked = 0 AND created_time >= ?", subID, sinceMs).
		Pluck("ip", &ips).Error
	return ips, err
}

// ListAllRecentSubscriptionPullIPs returns distinct allowed client IPs per
// subscription at or after sinceMs (batch query for subscription list view).
func (r *Repository) ListAllRecentSubscriptionPullIPs(sinceMs int64) (map[int64][]string, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []struct {
		SubscriptionID int64
		IP             string
	}
	err := r.db.Model(&model.SubscriptionPullLog{}).
		Select("DISTINCT subscription_id, ip").
		Where("blocked = 0 AND created_time >= ?", sinceMs).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]string)
	for _, row := range rows {
		out[row.SubscriptionID] = append(out[row.SubscriptionID], row.IP)
	}
	return out, nil
}
