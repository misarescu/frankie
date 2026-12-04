package main

import (
	"testing"

	"github.com/misarescu/frankie/internal/tracker"
)

// The binary only wires configuration; behavior is tested in internal/webhooks.
func TestRunRequiresItsConfiguration(t *testing.T) {
	t.Setenv("FRANKIE_DATABASE_URL", "")
	t.Setenv("FRANKIE_CREDENTIALS_KEY", "")
	if err := run(nil); err == nil {
		t.Error("run without FRANKIE_DATABASE_URL succeeded")
	}
	t.Setenv("FRANKIE_DATABASE_URL", "postgres://localhost:1/none")
	if err := run(nil); err == nil {
		t.Error("run without FRANKIE_CREDENTIALS_KEY succeeded")
	}
}

// The receiver decodes the deliveries of each tracker kind the control plane
// has a connector for (M19, D241).
func TestTrackerDecodersCoverBothKinds(t *testing.T) {
	got := trackerDecoders()
	for _, kind := range []tracker.Kind{tracker.KindJira, tracker.KindLinear} {
		if got[kind] == nil {
			t.Errorf("no webhook decoder for %s", kind)
		}
	}
	if len(got) != 2 {
		t.Errorf("decoders = %d, want jira and linear only", len(got))
	}
}
