package fundsource

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testProvider(t *testing.T, fn http.HandlerFunc) *EastMoney {
	t.Helper()
	server := httptest.NewServer(fn)
	t.Cleanup(server.Close)
	return &EastMoney{Client: server.Client(), historyURL: server.URL + "/history", nameURL: server.URL + "/name"}
}

func TestHistorySortAndCutoff(t *testing.T) {
	today := Today().Format("2006-01-02")
	yesterday := Today().AddDate(0, 0, -1).Format("2006-01-02")
	old := Today().AddDate(0, 0, -35).Format("2006-01-02")
	p := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("fundCode") != "008540" || r.URL.Query().Get("pageSize") != "30" || r.Header.Get("Referer") == "" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		fmt.Fprintf(w, "{\"ErrCode\":0,\"Data\":{\"LSJZList\":[{\"FSRQ\":%q,\"DWJZ\":\"1.01\",\"JZZZL\":\"-0.25\"},{\"FSRQ\":%q,\"DWJZ\":\"1.02\",\"JZZZL\":\"0.99\"},{\"FSRQ\":%q,\"DWJZ\":\"1.00\",\"JZZZL\":\"0\"}]}}", yesterday, today, old)
	})
	points, err := p.History(context.Background(), "008540")
	if err != nil || len(points) != 2 || points[0].Date != today || points[1].Growth != -0.25 {
		t.Fatalf("points=%+v err=%v", points, err)
	}
}

func TestHistoryRejectsInvalidResponses(t *testing.T) {
	today := Today().Format("2006-01-02")
	row := func(date, value, growth string) string {
		return fmt.Sprintf("{\"FSRQ\":%q,\"DWJZ\":%q,\"JZZZL\":%q}", date, value, growth)
	}
	wrap := func(rows string) string { return "{\"ErrCode\":0,\"Data\":{\"LSJZList\":[" + rows + "]}}" }
	cases := map[string]string{
		"html":           "<html>not found</html>",
		"upstream error": "{\"ErrCode\":1}",
		"missing status": "{\"Data\":{\"LSJZList\":[" + row(today, "1", "0") + "]}}",
		"empty":          wrap(""),
		"invalid date":   wrap(row("2026-02-30", "1", "0")),
		"future":         wrap(row(Today().AddDate(0, 0, 1).Format("2006-01-02"), "1", "0")),
		"zero":           wrap(row(today, "0", "0")),
		"nan":            wrap(row(today, "NaN", "0")),
		"infinity":       wrap(row(today, "1", "Inf")),
		"missing growth": wrap(row(today, "1", "")),
		"duplicate":      wrap(row(today, "1", "0") + "," + row(today, "2", "0")),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			p := testProvider(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
			if _, err := p.History(context.Background(), "008540"); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestHistoryRetryAndCancellation(t *testing.T) {
	var attempts atomic.Int32
	p := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, "{\"ErrCode\":0,\"Data\":{\"LSJZList\":[{\"FSRQ\":%q,\"DWJZ\":\"1\",\"JZZZL\":\"0\"}]}}", Today().Format("2006-01-02"))
	})
	if _, err := p.History(context.Background(), "008540"); err != nil || attempts.Load() != 2 {
		t.Fatalf("attempts=%d err=%v", attempts.Load(), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.History(ctx, "008540"); err == nil {
		t.Fatal("expected cancellation")
	}
}

func TestExactName(t *testing.T) {
	p := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != "008540" {
			t.Error("missing code")
		}
		fmt.Fprint(w, "{\"ErrCode\":0,\"Datas\":[{\"CODE\":\"008541\",\"NAME\":\"wrong code\",\"CATEGORY\":700},{\"CODE\":\"008540\",\"NAME\":\"wrong type\",\"CATEGORY\":1},{\"CODE\":\"008540\",\"NAME\":\" exact fund \",\"CATEGORY\":700}]}")
	})
	name, err := p.Name(context.Background(), "008540")
	if err != nil || name != "exact fund" {
		t.Fatalf("name=%q err=%v", name, err)
	}
}

func TestLiveEastMoney(t *testing.T) {
	if os.Getenv("FUND_SOURCE_LIVE_TEST") != "1" {
		t.Skip("opt-in live network smoke test")
	}
	p := NewEastMoney()
	codes := strings.Fields("011839 007475 008540 012414 001887 005303 588000 161128 510300 161725 001607 004243 000001")
	for _, code := range codes {
		t.Run(code, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			points, err := p.History(ctx, code)
			if err != nil {
				t.Fatal(err)
			}
			name, err := p.Name(ctx, code)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %s, latest=%s NAV=%.4f history=%d", code, name, points[0].Date, points[0].Value, len(points))
		})
	}
}
