package service

import (
	"context"
	"fmt"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// VerifyEpoch replays one epoch's logged commands for each good through a
// fresh book and checks every event matches the log. A nil error means
// every logged command replays to the logged events. It does not prove the
// log is complete: a record missing from the middle shifts later sequence
// numbers and fails, but an empty epoch or a log cut off at the tail
// replays cleanly. Callers that need completeness must also check the
// record count or last Seq against the ledger.
func VerifyEpoch(ctx context.Context, log ports.EventLogReader, port string, epoch int64, goods []domain.Asset) error {
	for _, g := range goods {
		recs, err := log.Records(ctx, port, epoch, g)
		if err != nil {
			return fmt.Errorf("read %s: %w", g, err)
		}
		if _, err := Replay(port, epoch, g, recs); err != nil {
			return fmt.Errorf("replay %s/%d/%s: %w", port, epoch, g, err)
		}
	}
	return nil
}
