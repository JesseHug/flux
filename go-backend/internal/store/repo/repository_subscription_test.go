package repo

import (
	"encoding/json"
	"testing"

	"go-backend/internal/store/model"
)

func TestMigrateLegacySubscriptions(t *testing.T) {
	path := t.TempDir() + "/sub.db"
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a 3.0.10 database: no subscriptions yet, the old token and
	// settings in vite_config, one shared user.
	db := r.DB()
	if err := db.Where("1 = 1").Delete(&model.Subscription{}).Error; err != nil {
		t.Fatal(err)
	}
	token := "0123456789abcdef0123456789abcdef"
	for k, v := range map[string]string{legacySubTokenKey: token, legacySubRename: "a => b", legacySubRegions: "true"} {
		if err := db.Create(&model.ViteConfig{Name: k, Value: v, Time: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.SubUser{Name: "小明", Token: "fedcba9876543210fedcba9876543210", UUID: "u-1",
		Password: "p-1", InboundIDs: "3,5", ExpireTime: 99, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}).Error; err != nil {
		t.Fatal(err)
	}
	_ = r.Close()

	r, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	subs, err := r.ListSubscriptions()
	if err != nil || len(subs) != 2 {
		t.Fatalf("subscriptions: %v %v", subs, err)
	}
	def, share := subs[0], subs[1]
	var opts map[string]interface{}
	_ = json.Unmarshal([]byte(def.Options), &opts)
	if def.Kind != model.SubscriptionShare || def.UUID == "" || def.Token != token || def.SourceAll != 1 || opts["rename"] != "a => b" || opts["regionGroups"] != true {
		t.Fatalf("default keeps the old link and settings: %+v", def)
	}
	if share.Kind != model.SubscriptionShare || share.Token != "fedcba9876543210fedcba9876543210" || share.UUID != "u-1" ||
		share.InboundIDs != "3,5" || share.SourceAll != 0 || share.ExpireTime != 99 {
		t.Fatalf("shared user keeps link, credentials and inbounds: %+v", share)
	}
	var left int64
	db = r.DB()
	db.Model(&model.ViteConfig{}).Where("name = ?", legacySubTokenKey).Count(&left)
	if left != 0 {
		t.Fatal("the old token must be removed so it can't be used again")
	}
	db.Model(&model.SubUser{}).Count(&left)
	if left != 0 {
		t.Fatal("shared users are moved, not copied")
	}
}

func TestApplySubscriptionCounterSamplesSkipsDeletedSubscriptions(t *testing.T) {
	path := t.TempDir() + "/sub-counters.db"
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	subs, err := r.ListSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	var activeSub model.Subscription
	if len(subs) == 0 {
		def, err := r.DefaultSubscription(1000)
		if err != nil {
			t.Fatal(err)
		}
		activeSub = *def
	} else {
		activeSub = subs[0]
	}

	disabledSub := model.Subscription{
		Name: "disabled", Kind: model.SubscriptionShare, Token: "disabledtoken000000000000000000",
		UUID: "11111111-1111-4111-8111-111111111111", Password: "pw", SourceAll: 1, Enabled: 0,
		CreatedTime: 1000, UpdatedTime: 1000, TrafficSince: 1000,
	}
	if err := r.SaveSubscription(&disabledSub); err != nil {
		t.Fatal(err)
	}

	deletedSub := model.Subscription{
		Name: "to-delete", Kind: model.SubscriptionShare, Token: "deletedtoken0000000000000000000",
		UUID: "22222222-2222-4222-8222-222222222222", Password: "pw2", SourceAll: 1, Enabled: 1,
		CreatedTime: 1000, UpdatedTime: 1000, TrafficSince: 1000,
	}
	if err := r.SaveSubscription(&deletedSub); err != nil {
		t.Fatal(err)
	}
	deletedID := deletedSub.ID
	if err := r.DeleteSubscription(deletedID); err != nil {
		t.Fatal(err)
	}

	err = r.ApplySubscriptionCounterSamples(1, "epoch-1", []SubscriptionCounterSample{
		{SubscriptionID: activeSub.ID, Direction: "up", Bytes: 120},
		{SubscriptionID: disabledSub.ID, Direction: "down", Bytes: 340},
		{SubscriptionID: deletedID, Direction: "up", Bytes: 9999},
		{SubscriptionID: deletedID, Direction: "down", Bytes: 8888},
	}, 2000)
	if err != nil {
		t.Fatal(err)
	}

	gotActive, err := r.GetSubscription(activeSub.ID)
	if err != nil || gotActive == nil || gotActive.UploadBytes != 120 {
		t.Fatalf("active subscription traffic = %+v, err=%v", gotActive, err)
	}
	gotDisabled, err := r.GetSubscription(disabledSub.ID)
	if err != nil || gotDisabled == nil || gotDisabled.DownloadBytes != 340 {
		t.Fatalf("disabled subscription should still record final traffic: %+v, err=%v", gotDisabled, err)
	}
	var deletedRows int64
	if err := r.DB().Model(&model.SubscriptionCounter{}).Where("subscription_id = ?", deletedID).Count(&deletedRows).Error; err != nil {
		t.Fatal(err)
	}
	if deletedRows != 0 {
		t.Fatalf("deleted subscription must not recreate subscription_counter rows, got %d", deletedRows)
	}
}
