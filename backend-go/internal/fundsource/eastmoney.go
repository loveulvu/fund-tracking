package fundsource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxResponseBytes = 2 << 20

type EastMoney struct {
	Client     *http.Client
	historyURL string
	nameURL    string
}

func NewEastMoney() *EastMoney {
	return &EastMoney{
		Client:     &http.Client{Timeout: 10 * time.Second},
		historyURL: "https://api.fund.eastmoney.com/f10/lsjz",
		nameURL:    "https://fundsuggest.eastmoney.com/FundSearch/api/FundSearchAPI.ashx",
	}
}

func (p *EastMoney) get(ctx context.Context, endpoint string, query url.Values, out any) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	u.RawQuery = query.Encode()
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0")
		req.Header.Set("Referer", "https://fund.eastmoney.com/")
		req.Header.Set("Accept", "application/json")
		resp, err := p.Client.Do(req)
		if err == nil {
			status := resp.StatusCode
			if status == http.StatusOK {
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
				resp.Body.Close()
				if readErr != nil {
					return readErr
				}
				if len(body) > maxResponseBytes {
					return fmt.Errorf("fund source response too large")
				}
				if err := json.Unmarshal(body, out); err != nil {
					return fmt.Errorf("invalid fund source JSON: %w", err)
				}
				return nil
			}
			resp.Body.Close()
			err = fmt.Errorf("fund source HTTP %d", status)
			if status < 500 && status != 429 {
				return err
			}
		}
		if attempt == 1 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("fund source request failed")
}

func finiteNumber(s string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid numeric value %q", s)
	}
	return v, nil
}

func (p *EastMoney) History(ctx context.Context, code string) ([]NAV, error) {
	var payload struct {
		ErrCode *int
		Data    struct {
			LSJZList []struct{ FSRQ, DWJZ, JZZZL string }
		}
	}
	err := p.get(ctx, p.historyURL, url.Values{"fundCode": {code}, "pageIndex": {"1"}, "pageSize": {"30"}}, &payload)
	if err != nil {
		return nil, err
	}
	if payload.ErrCode == nil || *payload.ErrCode != 0 || len(payload.Data.LSJZList) == 0 {
		return nil, fmt.Errorf("fund %s: upstream error or empty NAV history", code)
	}
	today := Today().Format("2006-01-02")
	cutoff := Today().AddDate(0, 0, -29).Format("2006-01-02")
	seen := map[string]bool{}
	points := make([]NAV, 0, len(payload.Data.LSJZList))
	for _, row := range payload.Data.LSJZList {
		date, err := time.Parse("2006-01-02", row.FSRQ)
		if err != nil || date.Format("2006-01-02") != row.FSRQ || row.FSRQ > today {
			return nil, fmt.Errorf("fund %s: invalid NAV date %q", code, row.FSRQ)
		}
		if seen[row.FSRQ] {
			return nil, fmt.Errorf("fund %s: duplicate NAV date %s", code, row.FSRQ)
		}
		seen[row.FSRQ] = true
		value, err := finiteNumber(row.DWJZ)
		if err != nil || value <= 0 {
			return nil, fmt.Errorf("fund %s: invalid NAV on %s", code, row.FSRQ)
		}
		growth, err := finiteNumber(row.JZZZL)
		if err != nil {
			return nil, fmt.Errorf("fund %s: invalid daily growth on %s: %w", code, row.FSRQ, err)
		}
		points = append(points, NAV{Date: row.FSRQ, Value: value, Growth: growth})
	}
	sort.Slice(points, func(i, j int) bool { return points[i].Date > points[j].Date })
	// Keep the newest published value even for a suspended fund; do not fabricate dates.
	n := 1
	for n < len(points) && points[n].Date >= cutoff {
		n++
	}
	return points[:n], nil
}

func (p *EastMoney) Name(ctx context.Context, code string) (string, error) {
	var payload struct {
		ErrCode *int
		Datas   []struct {
			CODE, NAME string
			CATEGORY   int
		}
	}
	if err := p.get(ctx, p.nameURL, url.Values{"m": {"1"}, "key": {code}}, &payload); err != nil {
		return "", err
	}
	if payload.ErrCode != nil && *payload.ErrCode == 0 {
		for _, row := range payload.Datas {
			if row.CODE == code && row.CATEGORY == 700 && strings.TrimSpace(row.NAME) != "" {
				return strings.TrimSpace(row.NAME), nil
			}
		}
	}
	return "", fmt.Errorf("fund %s: exact fund name not found", code)
}
