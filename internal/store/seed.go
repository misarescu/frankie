package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// seedBootstrapKey is the bootstrap_markers key that says the seed was applied.
const seedBootstrapKey = "preview_seed"

// ApplySeedOnce runs the *.sql files of dir, in name order, as one transaction
// after the migrations, the bootstrap and the repositories (M20.1, D266), and
// records a marker so a restart does not apply them again. It reports whether
// it applied them. A file's own BEGIN; and COMMIT; lines are dropped: the whole
// seed commits or none of it does. An empty dir is an error, since an operator
// who names a seed expects rows.
func (s *Store) ApplySeedOnce(ctx context.Context, dir string) (bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return false, fmt.Errorf("store: seed: %w", err)
	}
	if len(files) == 0 {
		return false, fmt.Errorf("store: seed: no *.sql files in %s", dir)
	}
	sort.Strings(files)
	var script strings.Builder
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return false, fmt.Errorf("store: seed: %w", err)
		}
		fmt.Fprintf(&script, "-- %s\n%s\n", filepath.Base(f), withoutTransactionLines(string(raw)))
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("store: seed begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after commit
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(7104211)"); err != nil {
		return false, fmt.Errorf("store: seed lock: %w", err)
	}
	q := s.q.WithTx(tx)
	applied, err := q.HasBootstrapMarker(ctx, seedBootstrapKey)
	if err != nil {
		return false, mapErr("check seed marker", err)
	}
	if applied {
		return false, nil
	}
	// No arguments: the simple protocol, which runs several statements.
	if _, err := tx.Exec(ctx, script.String()); err != nil {
		return false, fmt.Errorf("store: seed: %w", err)
	}
	if err := q.MarkBootstrapApplied(ctx, seedBootstrapKey); err != nil {
		return false, mapErr("mark seed applied", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: seed commit: %w", err)
	}
	return true, nil
}

// withoutTransactionLines drops the lines that are only BEGIN; or COMMIT;.
func withoutTransactionLines(sql string) string {
	lines := strings.Split(sql, "\n")
	out := lines[:0]
	for _, l := range lines {
		switch strings.ToUpper(strings.TrimSpace(l)) {
		case "BEGIN;", "COMMIT;":
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
