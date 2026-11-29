package store

import (
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// D154: a project's flag cleanup days default to 14, a change is recorded with
// who made it, and setting the same value records nothing.
func TestSetFlagCleanupDays(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	if p.FlagCleanupDays != domain.DefaultFlagCleanupDays || p.FlagsEnabled {
		t.Fatalf("a new project: cleanup days %d, flags enabled %v", p.FlagCleanupDays, p.FlagsEnabled)
	}

	got, err := s.SetFlagCleanupDays(ctx, p.ID, 30, "ana")
	if err != nil || got.FlagCleanupDays != 30 {
		t.Fatalf("SetFlagCleanupDays = %+v, %v", got, err)
	}
	if _, err := s.SetFlagCleanupDays(ctx, p.ID, 30, "bo"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetFlagCleanupDays(ctx, p.ID, 0, "bo"); err != nil {
		t.Fatalf("0 days (clean up at once) was refused: %v", err)
	}
	if reread, _ := s.GetProject(ctx, p.ID); reread.FlagCleanupDays != 0 {
		t.Errorf("stored cleanup days = %d, want 0", reread.FlagCleanupDays)
	}

	changes, err := s.ListProjectSettingChanges(ctx, p.ID)
	if err != nil || len(changes) != 2 {
		t.Fatalf("changes = %+v, %v; want two (the repeat of 30 is no change)", changes, err)
	}
	if c := changes[0]; c.Setting != SettingFlagCleanupDays || c.OldValue != "30" || c.NewValue != "0" || c.ChangedBy != "bo" {
		t.Errorf("newest change = %+v", c)
	}
	if c := changes[1]; c.OldValue != "14" || c.NewValue != "30" || c.ChangedBy != "ana" {
		t.Errorf("older change = %+v", c)
	}
	if other, _ := s.ListProjectSettingChanges(ctx, mustProject(t, s).ID); len(other) != 0 {
		t.Errorf("another project lists %d changes", len(other))
	}
}

func TestSetFlagCleanupDaysValidation(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	for _, days := range []int{-1, domain.MaxFlagCleanupDays + 1} {
		if _, err := s.SetFlagCleanupDays(ctx, p.ID, days, "ana"); err == nil {
			t.Errorf("%d days was accepted", days)
		}
	}
	if _, err := s.SetFlagCleanupDays(ctx, p.ID, domain.MaxFlagCleanupDays, "ana"); err != nil {
		t.Errorf("%d days was refused: %v", domain.MaxFlagCleanupDays, err)
	}
	if _, err := s.SetFlagCleanupDays(ctx, p.ID, 5, " "); err == nil {
		t.Error("a change without an actor was accepted")
	}
	if _, err := s.SetFlagCleanupDays(ctx, domain.NewID(), 5, "ana"); err == nil {
		t.Error("a change to an unknown project was accepted")
	}
}

// D159: intake keeps the project's flags.enabled.
func TestSetProjectFlagsEnabled(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	for _, want := range []bool{true, true, false} {
		if err := s.SetProjectFlagsEnabled(ctx, p.ID, want); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetProject(ctx, p.ID); got.FlagsEnabled != want {
			t.Errorf("flags enabled = %v, want %v", got.FlagsEnabled, want)
		}
	}
}
