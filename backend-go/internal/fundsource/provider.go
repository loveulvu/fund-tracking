package fundsource

import (
	"context"
	"time"
)

// NAV represents a published daily net asset value, not an intraday estimate.
type NAV struct {
	Date   string
	Value  float64
	Growth float64
}

type Provider interface {
	History(ctx context.Context, code string) ([]NAV, error)
	Name(ctx context.Context, code string) (string, error)
}

// Today uses China market calendar dates without relying on the server timezone.
func Today() time.Time { return time.Now().In(time.FixedZone("CST", 8*60*60)) }
