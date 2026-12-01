package main

import (
	"context"
	"os"
	"testing"
	"time"

	updatepkg "fund-tracking-backend-go/internal/update"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestRecoveryLocalImportHistory(t *testing.T) {
	if os.Getenv("FUND_RECOVERY_LOCAL_MONGO_TEST") != "1" {
		t.Skip("requires a dedicated local MongoDB at 127.0.0.1:37017 and live data source")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI("mongodb://127.0.0.1:37017"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	if err := client.Ping(ctx, nil); err != nil {
		t.Fatal(err)
	}
	oldClient, oldFunds, oldService := mongoClient, fundCollection, fundUpdateService
	defer func() { mongoClient, fundCollection, fundUpdateService = oldClient, oldFunds, oldService }()
	mongoClient = client
	fundCollection = client.Database("fund_tracking").Collection("fund_data")
	if err := ensureFundDailySnapshotIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	fundUpdateService = updatepkg.NewService(fundCollection, client.Database("fund_tracking").Collection("watchlists"), nil, appLogger, nil, nil, nil)
	code := "000001"
	if n, err := fundCollection.CountDocuments(ctx, bson.M{"fund_code": code}); err != nil || n != 0 {
		t.Fatalf("test requires fresh isolated MongoDB, count=%d err=%v", n, err)
	}
	resp, status, err := importFundByCode(ctx, code)
	if err != nil || status != 201 || resp.Result != "imported" || resp.Fund.IsSeed {
		t.Fatalf("import: status=%d response=%+v err=%v", status, resp, err)
	}
	points, err := findFundHistory(ctx, code, "30d")
	if err != nil || len(points) < 10 {
		t.Fatalf("history points=%d err=%v", len(points), err)
	}
	short, err := findFundHistory(ctx, code, "7d")
	if err != nil || len(short) == 0 || len(short) > 7 {
		t.Fatalf("7d points=%d err=%v", len(short), err)
	}
	if points[len(points)-1].Date != resp.Fund.NetValueDate {
		t.Fatal("latest snapshot disagrees with imported fund")
	}
	funds, err := fetchFundHistory(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertFundDailySnapshots(ctx, funds); err != nil {
		t.Fatal(err)
	}
	after, err := findFundHistory(ctx, code, "30d")
	if err != nil || len(after) != len(points) {
		t.Fatalf("duplicate snapshots: before=%d after=%d err=%v", len(points), len(after), err)
	}
	resp2, status, err := importFundByCode(ctx, code)
	if err != nil || status != 200 || resp2.Result != "existing" {
		t.Fatalf("repeat import: status=%d response=%+v err=%v", status, resp2, err)
	}
	t.Logf("import status=%s warnings=%v, 7d=%d 30d=%d, duplicate import and snapshots passed", resp.Status, resp.Warnings, len(short), len(points))
}
