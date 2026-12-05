package store

import (
	"os"
	"path/filepath"
	"testing"
)

func writeSeed(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func countProjects(t *testing.T, s *Store, name string) int {
	t.Helper()
	var n int
	if err := s.Pool().QueryRow(t.Context(), `SELECT count(*) FROM projects WHERE name = $1`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// M20.1 (D266): the seed applies once, in name order, and a restart does not apply it again.
func TestApplySeedOnce(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	// 02 reads what 01 wrote; the files' own BEGIN and COMMIT lines are dropped.
	dir := writeSeed(t, map[string]string{
		"02-second.sql": "BEGIN;\nUPDATE projects SET key_prefix = 'sd2' WHERE name = 'seeded';\nCOMMIT;\n",
		"01-first.sql":  "BEGIN;\nINSERT INTO projects (id, name, key_prefix) VALUES (gen_random_uuid(), 'seeded', 'sd1');\nCOMMIT;\n",
		"notes.txt":     "not sql",
	})
	applied, err := s.ApplySeedOnce(ctx, dir)
	if err != nil || !applied {
		t.Fatalf("first ApplySeedOnce = %v, %v; want applied", applied, err)
	}
	var prefix string
	if err := s.Pool().QueryRow(ctx, `SELECT key_prefix FROM projects WHERE name = 'seeded'`).Scan(&prefix); err != nil || prefix != "sd2" {
		t.Fatalf("seeded project prefix = %q, %v; want sd2 (name order)", prefix, err)
	}
	applied, err = s.ApplySeedOnce(ctx, dir)
	if err != nil || applied {
		t.Fatalf("second ApplySeedOnce = %v, %v; want not applied", applied, err)
	}
	if n := countProjects(t, s, "seeded"); n != 1 {
		t.Fatalf("seeded projects = %d after a restart, want 1", n)
	}
}

// M20.1 (D266): a seed that fails leaves nothing behind and no marker, so the next start tries again.
func TestApplySeedOnceRollsBack(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	dir := writeSeed(t, map[string]string{
		"01-ok.sql":  "INSERT INTO projects (id, name, key_prefix) VALUES (gen_random_uuid(), 'half', 'hf1');\n",
		"02-bad.sql": "INSERT INTO no_such_table VALUES (1);\n",
	})
	if applied, err := s.ApplySeedOnce(ctx, dir); err == nil || applied {
		t.Fatalf("ApplySeedOnce = %v, %v; want an error", applied, err)
	}
	if n := countProjects(t, s, "half"); n != 0 {
		t.Fatalf("half-applied seed left %d projects", n)
	}
	if err := os.WriteFile(filepath.Join(dir, "02-bad.sql"), []byte("SELECT 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if applied, err := s.ApplySeedOnce(ctx, dir); err != nil || !applied {
		t.Fatalf("retry = %v, %v; want applied", applied, err)
	}
}

// M20.1 (D266): naming a directory without SQL is an error, not a silent no-op.
func TestApplySeedOnceEmptyDir(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.ApplySeedOnce(t.Context(), t.TempDir()); err == nil {
		t.Fatal("ApplySeedOnce on an empty directory returned no error")
	}
}
