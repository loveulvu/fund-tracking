package update

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"testing"
	"time"

	"fund-tracking-backend-go/internal/fundsource"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestValidateFetchedFundRejectsInvalidValues(t *testing.T) {
	valid := Fund{FundCode: "008540", FundName: "fund", NetValue: 1, DayGrowth: 0, NetValueDate: fundsource.Today().Format("2006-01-02"), UpdateTime: "now"}
	if err := validateFetchedFund("008540", valid); err != nil {
		t.Fatal(err)
	}
	cases := []func(*Fund){
		func(f *Fund) { f.FundCode = "000001" },
		func(f *Fund) { f.NetValue = math.NaN() },
		func(f *Fund) { f.DayGrowth = math.Inf(1) },
		func(f *Fund) { f.NetValueDate = "2026-02-30" },
		func(f *Fund) { f.NetValueDate = fundsource.Today().AddDate(0, 0, 1).Format("2006-01-02") },
	}
	for i, mutate := range cases {
		f := valid
		mutate(&f)
		if validateFetchedFund("008540", f) == nil {
			t.Errorf("case %d accepted invalid fund", i)
		}
	}
}

func TestRecoveryMongoLive(t *testing.T) {
	if os.Getenv("FUND_RECOVERY_LOCAL_MONGO_TEST") != "1" {
		t.Skip("requires dedicated local MongoDB at 127.0.0.1:37017 and live data source")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI("mongodb://127.0.0.1:37017"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	if err := client.Ping(ctx, nil); err != nil {
		t.Fatal(err)
	}
	db := client.Database(fmt.Sprintf("fund_recovery_update_test_%d", time.Now().UnixNano()))
	defer db.Drop(context.Background())
	funds := db.Collection("fund_data")
	watches := db.Collection("watchlists")
	snapshots := db.Collection("snapshots")
	if _, err := snapshots.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "fund_code", Value: 1}, {Key: "date", Value: 1}}, Options: options.Index().SetUnique(true)}); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"011839", "007475", "000001"} {
		if _, err := funds.InsertOne(ctx, bson.M{"fund_code": code, "fund_name": "existing name " + code, "is_seed": false, "net_value_date": "2026-01-01", "net_value": 1.0, "fund_company": "preserved metadata"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := watches.InsertOne(ctx, bson.M{"fundCode": "000001"}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	writes := map[string]int{}
	s := NewService(funds, watches, nil, nil, func(ctx context.Context, points []Fund) error {
		if len(points) == 0 {
			return errors.New("empty snapshots")
		}
		models := make([]mongo.WriteModel, 0, len(points))
		for _, p := range points {
			models = append(models, mongo.NewUpdateOneModel().SetFilter(bson.M{"fund_code": p.FundCode, "date": p.NetValueDate}).SetUpdate(bson.M{"$set": bson.M{"net_value": p.NetValue}}).SetUpsert(true))
		}
		_, err := snapshots.BulkWrite(ctx, models)
		mu.Lock()
		writes[points[0].FundCode] = len(points)
		mu.Unlock()
		return err
	}, nil, nil)
	first := s.executeFundUpdate(ctx)
	t.Logf("first update: status=%s total=%d updated=%d failed=%v", first.Status, first.Total, first.Updated, first.Failed)
	if first.Status != "success" || first.Total != 13 || first.Updated != 13 {
		t.Fatal(first)
	}
	count, err := snapshots.CountDocuments(ctx, bson.M{})
	if err != nil || count < 13 {
		t.Fatalf("snapshot count=%d err=%v", count, err)
	}
	second := s.executeFundUpdate(ctx)
	if second.Status != "success" || second.Updated != 13 {
		t.Fatal(second)
	}
	count2, err := snapshots.CountDocuments(ctx, bson.M{})
	if err != nil || count2 != count {
		t.Fatalf("non-idempotent snapshots: %d -> %d, err=%v", count, count2, err)
	}
	var stored struct {
		Date    string  `bson:"net_value_date"`
		Seed    bool    `bson:"is_seed"`
		Company string  `bson:"fund_company"`
		Value   float64 `bson:"net_value"`
	}
	if err := funds.FindOne(ctx, bson.M{"fund_code": "000001"}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.Seed || stored.Company != "preserved metadata" || stored.Date < "2026-11-01" {
		t.Fatalf("bad stored fund: %+v", stored)
	}
	stale := Fund{FundCode: "000001", FundName: "stale", NetValue: 0.5, NetValueDate: "2026-01-01", UpdateTime: "test", IsSeed: true}
	if err := s.upsertFundBasicInfo(ctx, stale); err == nil {
		t.Fatal("stale write accepted")
	}
	var after bson.M
	if err := funds.FindOne(ctx, bson.M{"fund_code": "000001"}).Decode(&after); err != nil {
		t.Fatal(err)
	}
	if after["net_value_date"] != stored.Date || after["net_value"] != stored.Value || after["is_seed"] != false {
		t.Fatalf("stale write changed stored record: %v", after)
	}
	n, err := funds.CountDocuments(ctx, bson.M{"fund_code": "000001"})
	if err != nil || n != 1 {
		t.Fatalf("duplicate record count=%d err=%v", n, err)
	}
	s.upsertSnapshot = func(context.Context, []Fund) error { return errors.New("injected snapshot failure") }
	failed := s.updateSingleFund(ctx, "008540")
	if failed.OK || failed.Stage != "snapshot" {
		t.Fatalf("snapshot failure reported as success: %+v", failed)
	}
	t.Logf("13 funds, %d snapshots, repeated update idempotent, stale guard and seed/metadata preservation passed", count)
}
