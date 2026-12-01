package update

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"fund-tracking-backend-go/internal/fundsource"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var defaultFundCodes = []string{
	"008540",
	"012414",
	"001887",
	"005303",
	"588000",
	"161128",
	"510300",
	"161725",
	"001607",
	"004243",
}

type Fund struct {
	FundCode     string
	FundName     string
	NetValue     float64
	DayGrowth    float64
	NetValueDate string
	UpdateTime   any
	IsSeed       bool
}

type Response struct {
	Status       string   `json:"status"`
	Updated      int      `json:"updated"`
	Failed       []string `json:"failed"`
	Total        int      `json:"total"`
	DurationMs   int64    `json:"duration_ms"`
	TargetCodes  []string `json:"target_codes"`
	UpdatedCodes []string `json:"updated_codes"`
	FailedCodes  []string `json:"failed_codes"`
	SkippedCodes []string `json:"skipped_codes"`
}

type Service struct {
	fundCollection      *mongo.Collection
	watchlistCollection *mongo.Collection
	redisClient         *redis.Client
	logger              *slog.Logger
	upsertSnapshot      func(context.Context, []Fund) error
	provider            fundsource.Provider
	cleanupSnapshots    func(context.Context) error
	invalidateCache     func(context.Context, []string)
}

func NewService(
	fundCollection *mongo.Collection,
	watchlistCollection *mongo.Collection,
	redisClient *redis.Client,
	logger *slog.Logger,
	upsertSnapshot func(context.Context, []Fund) error,
	cleanupSnapshots func(context.Context) error,
	invalidateCache func(context.Context, []string),
) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		fundCollection:      fundCollection,
		watchlistCollection: watchlistCollection,
		redisClient:         redisClient,
		logger:              logger,
		upsertSnapshot:      upsertSnapshot,
		provider:            fundsource.NewEastMoney(),
		cleanupSnapshots:    cleanupSnapshots,
		invalidateCache:     invalidateCache,
	}
}

type updateFundResult struct {
	Code  string
	OK    bool
	Stage string
	Err   error
}

func (s *Service) fetchFundHistory(ctx context.Context, code string) ([]Fund, error) {
	if !isValidFundCode(code) {
		return nil, fmt.Errorf("invalid fund code")
	}
	var existing struct {
		FundName string `bson:"fund_name"`
		IsSeed   bool   `bson:"is_seed"`
	}
	err := s.fundCollection.FindOne(ctx, bson.M{"fund_code": code}).Decode(&existing)
	if err != nil && err != mongo.ErrNoDocuments {
		return nil, err
	}
	if err == mongo.ErrNoDocuments {
		for _, seed := range defaultFundCodes {
			if seed == code {
				existing.IsSeed = true
				break
			}
		}
	}
	name := strings.TrimSpace(existing.FundName)
	points, err := s.provider.History(ctx, code)
	if err != nil {
		return nil, err
	}
	if len(points) == 0 {
		return nil, fmt.Errorf("empty fund history")
	}
	if name == "" {
		name, err = s.provider.Name(ctx, code)
		if err != nil {
			return nil, err
		}
	}
	now := fundsource.Today().Format("2006-01-02 15:04")
	funds := make([]Fund, 0, len(points))
	for _, point := range points {
		fund := Fund{FundCode: code, FundName: name, NetValue: point.Value, DayGrowth: point.Growth, NetValueDate: point.Date, UpdateTime: now, IsSeed: existing.IsSeed}
		if err := validateFetchedFund(code, fund); err != nil {
			return nil, err
		}
		funds = append(funds, fund)
	}
	return funds, nil
}

func (s *Service) fetchFundBasicInfo(ctx context.Context, code string) (Fund, error) {
	funds, err := s.fetchFundHistory(ctx, code)
	if err != nil {
		return Fund{}, err
	}
	return funds[0], nil
}

func validateFetchedFund(requestedCode string, fund Fund) error {
	fundCode := strings.TrimSpace(fund.FundCode)
	if fundCode == "" {
		return fmt.Errorf("fund_code is empty")
	}
	if fundCode != requestedCode {
		return fmt.Errorf("fund_code mismatch: requested %s, got %s", requestedCode, fundCode)
	}
	if strings.TrimSpace(fund.FundName) == "" {
		return fmt.Errorf("fund_name is empty")
	}
	if date, err := time.Parse("2006-01-02", fund.NetValueDate); err != nil || date.Format("2006-01-02") != fund.NetValueDate || fund.NetValueDate > fundsource.Today().Format("2006-01-02") {
		return fmt.Errorf("net_value_date is invalid")
	}
	switch value := fund.UpdateTime.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("update_time is empty")
		}
	case nil:
		return fmt.Errorf("update_time is empty")
	default:
		if strings.TrimSpace(fmt.Sprint(value)) == "" {
			return fmt.Errorf("update_time is empty")
		}
	}
	if fund.NetValue <= 0 || math.IsNaN(fund.NetValue) || math.IsInf(fund.NetValue, 0) || math.IsNaN(fund.DayGrowth) || math.IsInf(fund.DayGrowth, 0) {
		return fmt.Errorf("net_value must be greater than 0")
	}
	return nil
}

func (s *Service) upsertFundBasicInfo(ctx context.Context, fund Fund) error {
	// Match by code, and compare the stored date inside the atomic update.
	// This avoids inserting a duplicate merely because the date predicate failed.
	dateOK := bson.M{"$lte": bson.A{bson.M{"$ifNull": bson.A{"$net_value_date", ""}}, fund.NetValueDate}}
	fields := bson.M{"fund_code": bson.M{"$literal": fund.FundCode}, "is_seed": bson.M{"$ifNull": bson.A{"$is_seed", fund.IsSeed}}}
	for key, value := range (bson.M{"fund_name": fund.FundName, "net_value": fund.NetValue, "day_growth": fund.DayGrowth, "net_value_date": fund.NetValueDate, "update_time": fund.UpdateTime}) {
		fields[key] = bson.M{"$cond": bson.A{dateOK, bson.M{"$literal": value}, "$" + key}}
	}
	var stored struct {
		Date string `bson:"net_value_date"`
	}
	err := s.fundCollection.FindOneAndUpdate(ctx, bson.M{"fund_code": fund.FundCode}, mongo.Pipeline{bson.D{{Key: "$set", Value: fields}}}, options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&stored)
	if err != nil {
		return err
	}
	if stored.Date != fund.NetValueDate {
		return fmt.Errorf("upstream NAV %s is older than stored NAV %s", fund.NetValueDate, stored.Date)
	}
	return nil
}

func isValidFundCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for _, char := range code {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func IsValidFundCode(code string) bool {
	return isValidFundCode(code)
}

func appendUniqueValidCode(codes []string, skipped []string, seen map[string]bool, skippedSeen map[string]bool, rawCode string) ([]string, []string) {
	code := strings.TrimSpace(rawCode)
	if !isValidFundCode(code) {
		if !skippedSeen[code] {
			skippedSeen[code] = true
			skipped = append(skipped, code)
		}
		return codes, skipped
	}
	if seen[code] {
		return codes, skipped
	}
	seen[code] = true
	codes = append(codes, code)
	return codes, skipped
}

func (s *Service) findWatchlistFundCodes(ctx context.Context) ([]string, error) {
	values, err := s.watchlistCollection.Distinct(ctx, "fundCode", bson.M{})
	if err != nil {
		return nil, err
	}
	codes := make([]string, 0, len(values))
	for _, value := range values {
		code, ok := value.(string)
		if !ok {
			code = fmt.Sprint(value)
		}
		codes = append(codes, code)
	}
	return codes, nil
}

func (s *Service) buildUpdateFundCodes(ctx context.Context) ([]string, []string, error) {
	codes := make([]string, 0, len(defaultFundCodes))
	skipped := make([]string, 0)
	seen := make(map[string]bool)
	skippedSeen := make(map[string]bool)

	for _, code := range defaultFundCodes {
		codes, skipped = appendUniqueValidCode(codes, skipped, seen, skippedSeen, code)
	}

	imported, err := s.fundCollection.Distinct(ctx, "fund_code", bson.M{})
	if err != nil {
		return nil, skipped, err
	}
	for _, value := range imported {
		codes, skipped = appendUniqueValidCode(codes, skipped, seen, skippedSeen, fmt.Sprint(value))
	}
	watchlistCodes, err := s.findWatchlistFundCodes(ctx)
	if err != nil {
		return nil, skipped, err
	}
	for _, code := range watchlistCodes {
		codes, skipped = appendUniqueValidCode(codes, skipped, seen, skippedSeen, code)
	}
	return codes, skipped, nil
}

func (s *Service) BuildUpdateFundCodes(ctx context.Context) ([]string, []string, error) {
	return s.buildUpdateFundCodes(ctx)
}

func (s *Service) executeFundUpdate(ctx context.Context) Response {
	start := time.Now()

	targetCodes, skippedCodes, err := s.buildUpdateFundCodes(ctx)
	if err != nil {
		return Response{
			Status: "failed", Updated: 0, Failed: []string{"build update fund codes failed: " + err.Error()},
			Total: 0, DurationMs: time.Since(start).Milliseconds(), TargetCodes: []string{},
			UpdatedCodes: []string{}, FailedCodes: []string{}, SkippedCodes: skippedCodes,
		}
	}

	updated := 0
	failed := make([]string, 0)
	updatedCodes := make([]string, 0, len(targetCodes))
	failedCodes := make([]string, 0)
	results := s.runUpdateWorkers(ctx, targetCodes, 3)
	completedCodes := make(map[string]bool)
	for _, result := range results {
		completedCodes[result.Code] = true
		if !result.OK {
			failed = append(failed, result.Code+":"+result.Stage+" failed:"+result.Err.Error())
			failedCodes = append(failedCodes, result.Code)
			continue
		}
		updated++
		updatedCodes = append(updatedCodes, result.Code)
	}

	missingReason := "no result returned"
	if ctx.Err() != nil {
		missingReason = ctx.Err().Error()
	}
	for _, fundCode := range targetCodes {
		if !completedCodes[fundCode] {
			failed = append(failed, fundCode+":timeout failed:"+missingReason)
			failedCodes = append(failedCodes, fundCode)
		}
	}

	if s.cleanupSnapshots != nil {
		if err := s.cleanupSnapshots(ctx); err != nil {
			s.logger.Error("fund_snapshot_cleanup_failed", "error", err)
		}
	}

	status := "success"
	if len(failed) > 0 && updated > 0 {
		status = "partial_success"
	}
	if updated == 0 && len(failed) > 0 {
		status = "failed"
	}
	return Response{
		Status: status, Updated: updated, Failed: failed, Total: len(targetCodes),
		DurationMs: time.Since(start).Milliseconds(), TargetCodes: targetCodes,
		UpdatedCodes: updatedCodes, FailedCodes: failedCodes, SkippedCodes: skippedCodes,
	}
}

func (s *Service) invalidateFundDetailCache(ctx context.Context, codes []string) {
	if s.invalidateCache != nil {
		s.invalidateCache(ctx, codes)
	}
}

func (s *Service) updateSingleFund(ctx context.Context, fundCode string) updateFundResult {
	funds, err := s.fetchFundHistory(ctx, fundCode)
	if err != nil {
		return updateFundResult{Code: fundCode, Stage: "fetch", Err: err}
	}
	// Snapshot first: if it fails, the task must not report a successful update.
	if s.upsertSnapshot != nil {
		if err := s.upsertSnapshot(ctx, funds); err != nil {
			return updateFundResult{Code: fundCode, Stage: "snapshot", Err: err}
		}
	}
	if err := s.upsertFundBasicInfo(ctx, funds[0]); err != nil {
		return updateFundResult{Code: fundCode, Stage: "upsert", Err: err}
	}
	return updateFundResult{Code: fundCode, OK: true}
}

func (s *Service) FetchFundBasicInfo(ctx context.Context, fundCode string) (Fund, error) {
	return s.fetchFundBasicInfo(ctx, fundCode)
}

func (s *Service) FetchFundHistory(ctx context.Context, fundCode string) ([]Fund, error) {
	return s.fetchFundHistory(ctx, fundCode)
}

func ValidateFetchedFund(requestedCode string, fund Fund) error {
	return validateFetchedFund(requestedCode, fund)
}

func (s *Service) UpsertFundBasicInfo(ctx context.Context, fund Fund) error {
	return s.upsertFundBasicInfo(ctx, fund)
}

func (s *Service) runUpdateWorkers(ctx context.Context, targetCodes []string, workerCount int) []updateFundResult {
	if workerCount <= 0 {
		workerCount = 1
	}
	if len(targetCodes) == 0 {
		return nil
	}
	if workerCount > len(targetCodes) {
		workerCount = len(targetCodes)
	}
	jobs := make(chan string, workerCount)
	results := make(chan updateFundResult, len(targetCodes))
	for i := 0; i < workerCount; i++ {
		go func() {
			for fundCode := range jobs {
				results <- s.updateSingleFund(ctx, fundCode)
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, fundCode := range targetCodes {
			select {
			case <-ctx.Done():
				return
			case jobs <- fundCode:
			}
		}
	}()
	var updateResults []updateFundResult
	for i := 0; i < len(targetCodes); i++ {
		select {
		case <-ctx.Done():
			return updateResults
		case result := <-results:
			updateResults = append(updateResults, result)
		}
	}
	return updateResults
}
