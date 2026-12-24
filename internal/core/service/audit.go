package service

import (
	"context"
	"fmt"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// VerifyEpoch replays one epoch's logged commands for each good through a
// fresh book and checks every event matches the log. A nil error means the
// log is complete and the engine is deterministic for that epoch.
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
