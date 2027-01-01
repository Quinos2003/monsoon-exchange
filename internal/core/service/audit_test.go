package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// failingReader fails reads of one good and returns nothing for the rest.
type failingReader struct {
	good domain.Asset
	err  error
}

func (r failingReader) Records(_ context.Context, _ string, _ int64, good domain.Asset) ([]ports.MarketRecord, error) {
	if good == r.good {
		return nil, r.err
	}
	return nil, nil
}

func TestVerifyEpochReturnsReadErrors(t *testing.T) {
	boom := errors.New("boom")
	for _, g := range []domain.Asset{domain.Rice, domain.Salt} {
		err := VerifyEpoch(context.Background(), failingReader{good: g, err: boom}, "kaveri", 1, []domain.Asset{domain.Rice, domain.Salt})
		if !errors.Is(err, boom) {
			t.Fatalf("read error on %s: got %v", g, err)
		}
	}
}
