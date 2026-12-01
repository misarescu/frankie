package store

import "testing"

// D181: an admin change is recorded with its actor and detail, listed newest
// first.
func TestSettingsChanges(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	if err := s.RecordSettingsChange(ctx, "repository.deleted", "a/b", "ana", map[string]any{"project_key": "ab", "project_issues": 3}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSettingsChange(ctx, "webhook_secret.rotated", "gh", "bo", nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListSettingsChanges(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("ListSettingsChanges = %v, %v", got, err)
	}
	if got[0].Kind != "webhook_secret.rotated" || got[0].Actor != "bo" {
		t.Errorf("newest = %+v", got[0])
	}
	if got[1].Subject != "a/b" || got[1].Actor != "ana" || got[1].Detail["project_key"] != "ab" || got[1].Detail["project_issues"] != float64(3) {
		t.Errorf("older = %+v", got[1])
	}
}
