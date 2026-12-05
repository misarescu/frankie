package store

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func previewInput(projectID uuid.UUID, number int, sha string) PreviewDesired {
	return PreviewDesired{ProjectID: projectID, Key: domain.PreviewKey("gc", "", number, true), AnchorRepo: "o/web", AnchorNumber: number,
		Desired: []domain.PreviewHead{
			{Repo: "o/web", Number: number, SHA: sha, Role: domain.PreviewRoleEntry},
			{Repo: "o/api", SHA: "base1", Role: domain.PreviewRoleDeployed, Base: true},
		},
		Entries:  []domain.PreviewEntry{{Name: "app", Repo: "o/web", Host: domain.PreviewHost(domain.PreviewKey("gc", "", number, true), "app", true, "xmischu.org"), Upstream: "http://web.svc/pr-1"}},
		PushedAt: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC), TTL: 72 * time.Hour}
}

func mustPreview(t *testing.T, s *Store, in PreviewDesired) domain.Preview {
	t.Helper()
	p, err := s.UpsertPreviewDesired(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// M20.1 (D260): a preview is created queued with its heads and entry points; the
// same change request again keeps the row, and expiry moves only with the head.
func TestUpsertPreviewDesired(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	in := previewInput(proj.ID, 12, "aaa")
	first := mustPreview(t, s, in)
	if first.Status != domain.PreviewQueued || first.Key != "gc-12" || first.AnchorNumber != 12 || first.QueuedAt == nil ||
		len(first.Desired) != 2 || first.Desired[0].Repo != "o/api" || len(first.Deployed) != 0 || len(first.Entries) != 1 ||
		string(first.DriverState) != "{}" || !first.NeedsDeploy() {
		t.Errorf("first = %+v", first)
	}
	if !first.LastPushAt.Equal(in.PushedAt) || !first.ExpiresAt.Equal(in.PushedAt.Add(72*time.Hour)) {
		t.Errorf("push %s expires %s", first.LastPushAt, first.ExpiresAt)
	}

	// The same heads later: the reconciler repeating itself does not keep it alive.
	later := in
	later.PushedAt = in.PushedAt.Add(24 * time.Hour)
	same := mustPreview(t, s, later)
	if same.ID != first.ID || !same.ExpiresAt.Equal(first.ExpiresAt) || !same.LastPushAt.Equal(first.LastPushAt) {
		t.Errorf("same heads: %+v, want expiry %s", same, first.ExpiresAt)
	}

	// A new head moves both forward, and keeps the row.
	push := previewInput(proj.ID, 12, "bbb")
	push.PushedAt = in.PushedAt.Add(24 * time.Hour)
	moved := mustPreview(t, s, push)
	if moved.ID != first.ID || !moved.LastPushAt.Equal(push.PushedAt) || !moved.ExpiresAt.Equal(push.PushedAt.Add(72*time.Hour)) {
		t.Errorf("new head: %+v", moved)
	}
	var web domain.PreviewHead
	for _, h := range moved.Desired {
		if h.Repo == "o/web" {
			web = h
		}
	}
	if web.SHA != "bbb" {
		t.Errorf("desired = %+v", moved.Desired)
	}

	// An older push never moves the expiry back.
	old := previewInput(proj.ID, 12, "ccc")
	old.PushedAt = in.PushedAt.Add(-time.Hour)
	if back := mustPreview(t, s, old); !back.ExpiresAt.Equal(moved.ExpiresAt) || !back.LastPushAt.Equal(moved.LastPushAt) {
		t.Errorf("an older push moved expiry to %s", back.ExpiresAt)
	}

	if _, err := s.UpsertPreviewDesired(t.Context(), PreviewDesired{ProjectID: proj.ID, Key: "gc-1", AnchorRepo: "o/web", AnchorNumber: 1, TTL: time.Hour}); err == nil {
		t.Error("a preview with no head was recorded")
	}
	for name, bad := range map[string]PreviewDesired{
		"no project": {Key: "gc-1", AnchorRepo: "o/web", AnchorNumber: 1, Desired: in.Desired, TTL: time.Hour},
		"no number":  {ProjectID: proj.ID, Key: "gc-1", AnchorRepo: "o/web", Desired: in.Desired, TTL: time.Hour},
		"bad key":    {ProjectID: proj.ID, Key: "GC_1", AnchorRepo: "o/web", AnchorNumber: 1, Desired: in.Desired, TTL: time.Hour},
		"no ttl":     {ProjectID: proj.ID, Key: "gc-1", AnchorRepo: "o/web", AnchorNumber: 1, Desired: in.Desired},
	} {
		if _, err := s.UpsertPreviewDesired(t.Context(), bad); err == nil {
			t.Errorf("%s: recorded", name)
		}
	}
}

// M20.1 (D260): a key belongs to one preview that exists; the run groups change
// requests and is kept.
func TestUpsertPreviewDesiredKeyAndRun(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	is := mustIssue(t, s, proj.ID, "running")
	run := mustRun(t, s, is.ID)
	in := previewInput(proj.ID, 5, "aaa")
	in.RunID = &run.ID
	p := mustPreview(t, s, in)
	if p.RunID == nil || *p.RunID != run.ID {
		t.Errorf("run = %v", p.RunID)
	}
	in.RunID = nil
	in.Desired[0].SHA = "bbb"
	if again := mustPreview(t, s, in); again.RunID == nil || *again.RunID != run.ID {
		t.Errorf("the run was lost: %v", again.RunID)
	}

	clash := previewInput(proj.ID, 6, "ccc")
	clash.Key = p.Key
	if _, err := s.UpsertPreviewDesired(t.Context(), clash); !errors.Is(err, ErrConflict) {
		t.Errorf("a second preview under the key = %v, want ErrConflict", err)
	}
}

// M20.1 (D260): the status moves by compare-and-set along the table.
func TestTransitionPreview(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	p := mustPreview(t, s, previewInput(proj.ID, 1, "aaa"))

	deploying, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewQueued, domain.PreviewDeploying, PreviewUpdate{})
	if err != nil || deploying.Status != domain.PreviewDeploying {
		t.Fatalf("deploying = %+v, %v", deploying, err)
	}
	if _, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewQueued, domain.PreviewDeploying, PreviewUpdate{}); !errors.Is(err, ErrConflict) {
		t.Errorf("a second actor taking the same step = %v, want ErrConflict", err)
	}
	if _, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewRemoved, PreviewUpdate{}); err == nil || errors.Is(err, ErrConflict) {
		t.Errorf("a move the table forbids = %v", err)
	}
	if _, err := s.TransitionPreview(t.Context(), uuid.New(), domain.PreviewQueued, domain.PreviewDeploying, PreviewUpdate{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing preview = %v, want ErrNotFound", err)
	}

	state := json.RawMessage(`{"commit":"c1"}`)
	ready, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewReady, PreviewUpdate{Deployed: deploying.Desired, DriverState: state})
	if err != nil || ready.Status != domain.PreviewReady || ready.NeedsDeploy() || string(ready.DriverState) != `{"commit": "c1"}` {
		t.Fatalf("ready = %+v, %v", ready, err)
	}

	// A new head makes it deploy again; a failure keeps the error, the deployed
	// heads and the driver state it had.
	push := previewInput(proj.ID, 1, "bbb")
	push.PushedAt = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if again := mustPreview(t, s, push); !again.NeedsDeploy() || again.Status != domain.PreviewReady {
		t.Fatalf("after a push = %+v", again)
	}
	if _, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewReady, domain.PreviewDeploying, PreviewUpdate{}); err != nil {
		t.Fatal(err)
	}
	failed, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewFailed, PreviewUpdate{Error: "the image did not start"})
	if err != nil || failed.Error != "the image did not start" || len(failed.Deployed) != 2 || string(failed.DriverState) != `{"commit": "c1"}` {
		t.Fatalf("failed = %+v, %v", failed, err)
	}
	if redeploy, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewFailed, domain.PreviewDeploying, PreviewUpdate{}); err != nil || redeploy.Error != "" {
		t.Errorf("redeploy keeps the error: %+v, %v", redeploy, err)
	}

	// Removal: the reason is kept through removing and removed.
	if _, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewRemoving, PreviewUpdate{RemoveReason: "gone"}); err == nil {
		t.Error("an unknown removal reason was recorded")
	}
	removing, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewRemoving, PreviewUpdate{RemoveReason: domain.PreviewRemovedMerged})
	if err != nil || removing.RemoveReason != domain.PreviewRemovedMerged || removing.RemovedAt != nil {
		t.Fatalf("removing = %+v, %v", removing, err)
	}
	removed, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewRemoving, domain.PreviewRemoved, PreviewUpdate{})
	if err != nil || removed.RemoveReason != domain.PreviewRemovedMerged || removed.RemovedAt == nil {
		t.Fatalf("removed = %+v, %v", removed, err)
	}
}

// M20.1 (D260): a preview with no room returns to the queue and keeps its place;
// a preview being removed is not updated by the reconciler.
func TestPreviewQueueAndRemoving(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	p := mustPreview(t, s, previewInput(proj.ID, 1, "aaa"))
	if _, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewQueued, domain.PreviewDeploying, PreviewUpdate{}); err != nil {
		t.Fatal(err)
	}
	back, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewQueued, PreviewUpdate{})
	if err != nil || back.QueuedAt == nil || !back.QueuedAt.Equal(*p.QueuedAt) {
		t.Fatalf("requeued = %+v, %v; want queued_at %v", back, err, p.QueuedAt)
	}
	if _, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewQueued, domain.PreviewRemoving, PreviewUpdate{RemoveReason: domain.PreviewRemovedClosed}); err != nil {
		t.Fatal(err)
	}
	push := previewInput(proj.ID, 1, "zzz")
	got := mustPreview(t, s, push)
	if got.ID != p.ID || got.Status != domain.PreviewRemoving {
		t.Errorf("a preview being removed was updated: %+v", got)
	}
	for _, h := range got.Desired {
		if h.SHA == "zzz" {
			t.Errorf("a preview being removed took the new head: %+v", got.Desired)
		}
	}
	if _, err := s.ExtendPreview(t.Context(), p.ID, time.Now().Add(time.Hour)); !errors.Is(err, ErrConflict) {
		t.Errorf("extending a preview being removed = %v, want ErrConflict", err)
	}
}

// M20.1 (D260): once removed, the key, the host and the change request are free
// for a new preview; the old row stays as history.
func TestPreviewRemovedFreesKeyAndHost(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	old := mustPreview(t, s, previewInput(proj.ID, 3, "aaa"))
	if _, err := s.TransitionPreview(t.Context(), old.ID, domain.PreviewQueued, domain.PreviewRemoved, PreviewUpdate{RemoveReason: domain.PreviewRemovedClosed}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetPreviewByHost(t.Context(), "gc-3.xmischu.org"); !errors.Is(err, ErrNotFound) {
		t.Errorf("host of a removed preview = %v, want ErrNotFound", err)
	}
	fresh := mustPreview(t, s, previewInput(proj.ID, 3, "bbb"))
	if fresh.ID == old.ID || fresh.Status != domain.PreviewQueued {
		t.Fatalf("fresh = %+v", fresh)
	}
	byKey, err := s.GetPreviewByKey(t.Context(), "gc-3")
	if err != nil || byKey.ID != fresh.ID {
		t.Errorf("by key = %+v, %v; want the preview that exists", byKey, err)
	}
	if _, err := s.TransitionPreview(t.Context(), fresh.ID, domain.PreviewQueued, domain.PreviewRemoved, PreviewUpdate{RemoveReason: domain.PreviewRemovedTTL}); err != nil {
		t.Fatal(err)
	}
	if latest, err := s.GetPreviewByKey(t.Context(), "gc-3"); err != nil || latest.ID != fresh.ID {
		t.Errorf("latest by key = %+v, %v; want the newest removed", latest, err)
	}
	if _, err := s.GetPreviewByKey(t.Context(), "gc-99"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing key = %v", err)
	}
}

func TestGetPreviewByHost(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	in := previewInput(proj.ID, 8, "aaa")
	in.Entries = append(in.Entries, domain.PreviewEntry{Name: "admin", Repo: "o/admin", Host: "gc-8-admin.xmischu.org", Upstream: "http://admin.svc"})
	p := mustPreview(t, s, in)
	got, e, err := s.GetPreviewByHost(t.Context(), "GC-8-Admin.xmischu.org.")
	if err != nil || got.ID != p.ID || e.Name != "admin" || e.Upstream != "http://admin.svc" {
		t.Errorf("by host = %+v, %+v, %v", got, e, err)
	}
	if _, e, err := s.GetPreviewByHost(t.Context(), "gc-8.xmischu.org"); err != nil || e.Name != "app" {
		t.Errorf("first entry = %+v, %v", e, err)
	}
	for _, host := range []string{"gc-9.xmischu.org", "xmischu.org", ""} {
		if _, _, err := s.GetPreviewByHost(t.Context(), host); !errors.Is(err, ErrNotFound) {
			t.Errorf("host %q = %v, want ErrNotFound", host, err)
		}
	}
}

func TestListPreviewsAndExtend(t *testing.T) {
	s := newTestStore(t)
	a, b := mustProject(t, s), mustProject(t, s)
	one := mustPreview(t, s, previewInput(a.ID, 1, "aaa"))
	two := mustPreview(t, s, previewInput(a.ID, 2, "aaa"))
	other := previewInput(b.ID, 1, "aaa")
	other.Key = "zz-1"
	mustPreview(t, s, other)
	gone := mustPreview(t, s, previewInput(a.ID, 3, "aaa"))
	if _, err := s.TransitionPreview(t.Context(), gone.ID, domain.PreviewQueued, domain.PreviewRemoved, PreviewUpdate{RemoveReason: domain.PreviewRemovedMerged}); err != nil {
		t.Fatal(err)
	}

	live, err := s.ListPreviews(t.Context(), a.ID, false)
	if err != nil || len(live) != 2 || live[0].ID != one.ID || live[1].ID != two.ID {
		t.Fatalf("live = %+v, %v", live, err)
	}
	all, err := s.ListPreviews(t.Context(), a.ID, true)
	if err != nil || len(all) != 3 || all[2].ID != gone.ID || all[2].Status != domain.PreviewRemoved {
		t.Fatalf("with removed = %+v, %v", all, err)
	}
	active, err := s.ListActivePreviews(t.Context())
	if err != nil || len(active) != 3 {
		t.Fatalf("active = %d, %v; want the three that exist in both projects", len(active), err)
	}
	for _, p := range active {
		if p.Status == domain.PreviewRemoved {
			t.Error("a removed preview is active")
		}
	}

	until := one.ExpiresAt.Add(48 * time.Hour)
	ext, err := s.ExtendPreview(t.Context(), one.ID, until)
	if err != nil || !ext.ExpiresAt.Equal(until) {
		t.Fatalf("extend = %+v, %v", ext, err)
	}
	if shorter, err := s.ExtendPreview(t.Context(), one.ID, one.ExpiresAt); err != nil || !shorter.ExpiresAt.Equal(until) {
		t.Errorf("extending to an earlier time = %+v, %v; want it kept", shorter, err)
	}
	if _, err := s.ExtendPreview(t.Context(), gone.ID, until); !errors.Is(err, ErrConflict) {
		t.Errorf("extending a removed preview = %v, want ErrConflict", err)
	}
	if _, err := s.ExtendPreview(t.Context(), uuid.New(), until); !errors.Is(err, ErrNotFound) {
		t.Errorf("extending a missing preview = %v, want ErrNotFound", err)
	}
}

// M20.1 (D260): the issue page finds the previews of an issue's change requests,
// the one a change request anchors and the one its run shares.
func TestPreviewsForIssue(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	is := mustIssue(t, s, proj.ID, "running")
	run := mustRun(t, s, is.ID)
	for _, cr := range []NewChangeRequest{
		{IssueID: is.ID, RunID: run.ID, Repo: "o/web", Number: 40, ProviderRef: "https://x/40", Branch: "agent/a", HeadSHA: "a"},
		{IssueID: is.ID, RunID: run.ID, Repo: "o/api", Number: 41, ProviderRef: "https://x/41", Branch: "agent/a", HeadSHA: "a"},
	} {
		if _, err := s.UpsertChangeRequest(t.Context(), cr); err != nil {
			t.Fatal(err)
		}
	}
	anchored := previewInput(proj.ID, 40, "aaa")
	mustPreview(t, s, anchored)
	byRun := previewInput(proj.ID, 99, "aaa")
	byRun.RunID = &run.ID
	byRunPreview := mustPreview(t, s, byRun)
	mustPreview(t, s, previewInput(proj.ID, 77, "aaa")) // another change request's

	got, err := s.PreviewsForIssue(t.Context(), is.ID)
	if err != nil || len(got) != 2 {
		t.Fatalf("previews = %+v, %v", got, err)
	}
	keys := map[string]bool{got[0].Key: true, got[1].Key: true}
	if !keys["gc-40"] || !keys[byRunPreview.Key] {
		t.Errorf("keys = %v", keys)
	}
	if _, err := s.TransitionPreview(t.Context(), byRunPreview.ID, domain.PreviewQueued, domain.PreviewRemoved, PreviewUpdate{RemoveReason: domain.PreviewRemovedMerged}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PreviewsForIssue(t.Context(), is.ID); err != nil || len(got) != 2 || got[0].Status == domain.PreviewRemoved || got[1].Status != domain.PreviewRemoved {
		t.Errorf("the ones that exist come first: %+v, %v", got, err)
	}
	if got, err := s.PreviewsForIssue(t.Context(), uuid.New()); err != nil || len(got) != 0 {
		t.Errorf("another issue = %+v, %v", got, err)
	}
}

// A project's deletion takes its previews with it, and a run's deletion only
// forgets the run.
func TestPreviewForeignKeys(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	p := mustPreview(t, s, previewInput(proj.ID, 1, "aaa"))
	if _, err := s.Pool().Exec(t.Context(), `DELETE FROM projects WHERE id = $1`, proj.ID); err != nil {
		t.Fatalf("delete project: %v", err)
	}
	if _, err := s.GetPreview(t.Context(), p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("preview of a deleted project = %v", err)
	}
}
