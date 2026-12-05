package store

import (
	"context"

	"github.com/google/uuid"
)

// VerifyRunStat is what the Verify pages show of a run beside its row (M20,
// D252).
type VerifyRunStat struct {
	// Evidence and Findings count what the run saved and filed so far.
	Evidence int
	Findings int
	// CostUSD is what the run's agent steps spent on models.
	CostUSD float64
	// RunID is the newest agent run of the run, or uuid.Nil before one starts.
	RunID uuid.UUID
}

// VerifyRunStats reads the stats of many Verify runs in one query; a run
// without agent run or evidence has zeros.
func (s *Store) VerifyRunStats(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]VerifyRunStat, error) {
	rows, err := s.q.VerifyRunStats(ctx, ids)
	if err != nil {
		return nil, mapErr("verify run stats", err)
	}
	out := make(map[uuid.UUID]VerifyRunStat, len(rows))
	for _, r := range rows {
		out[r.VerifyRunID] = VerifyRunStat{Evidence: int(r.Evidence), Findings: int(r.Findings), CostUSD: r.CostUsd, RunID: r.RunID}
	}
	return out, nil
}
