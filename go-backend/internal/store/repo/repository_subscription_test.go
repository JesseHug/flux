package repo

import (
	"testing"

	"go-backend/internal/store/model"
)

func TestDefaultSubscriptionCreatesNodeGroupAndCredentials(t *testing.T) {
	path := t.TempDir() + "/sub.db"
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	subs, err := r.ListSubscriptions()
	if err != nil || len(subs) != 1 {
		t.Fatalf("subscriptions: %v %v", subs, err)
	}
	def := subs[0]
	if def.UUID == "" || def.Password == "" || def.Token == "" || len(ParseGroupIDs(def.GroupIDs)) != 1 {
		t.Fatalf("default subscription missing credentials or group: %+v", def)
	}
	groups, err := r.ListNodeGroups()
	if err != nil || len(groups) != 1 || groups[0].SourceAll != 1 {
		t.Fatalf("expected seeded default node group: %+v err=%v", groups, err)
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
		Name: "disabled", Token: "disabledtoken000000000000000000",
		UUID: "11111111-1111-4111-8111-111111111111", Password: "pw", GroupIDs: activeSub.GroupIDs, Enabled: 0,
		CreatedTime: 1000, UpdatedTime: 1000, TrafficSince: 1000,
	}
	if err := r.SaveSubscription(&disabledSub); err != nil {
		t.Fatal(err)
	}

	deletedSub := model.Subscription{
		Name: "to-delete", Token: "deletedtoken0000000000000000000",
		UUID: "22222222-2222-4222-8222-222222222222", Password: "pw2", GroupIDs: activeSub.GroupIDs, Enabled: 1,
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
