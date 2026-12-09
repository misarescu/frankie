package verifymap

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

type fakeFiles map[string]string

func (f fakeFiles) FileAt(_ context.Context, _, path, _ string) ([]byte, bool, error) {
	v, ok := f[path]
	return []byte(v), ok, nil
}

// M20, D251: maintenance writes one verify-maintain issue for a project that has
// a map, none for one without, and none while one is open.
func TestMaintain_M20(t *testing.T) {
	for name, tc := range map[string]struct {
		files fakeFiles
		open  bool
		want  int
	}{
		"a map":    {fakeFiles{".factory/verify/README.md": "x"}, false, 1},
		"no map":   {fakeFiles{}, false, 0},
		"one open": {fakeFiles{".factory/verify/README.md": "x"}, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			is, wr := &fakeIssues{}, &fakeWriter{}
			if tc.open {
				is.issues = []store.IssueSummary{summary("gc-3", domain.IssueAwaitingHuman, domain.LabelVerifyMaintain)}
			}
			m := &Maintainer{Files: tc.files, Service: &Service{Issues: is, Writer: wr}}
			if err := m.Maintain(t.Context(), uuid.New(), "acme/web", "main"); err != nil {
				t.Fatal(err)
			}
			if len(wr.wrote) != tc.want || (tc.want == 1 && wr.wrote[0].CreatedBy != By) {
				t.Errorf("wrote %+v, want %d", wr.wrote, tc.want)
			}
		})
	}
}

// frk-30, D286: the maintenance timer's issue also carries the proven changes
// and marks them read with its own key.
func TestMaintainFeedsProvenChanges_frk30(t *testing.T) {
	changeID, issueID := uuid.New(), uuid.New()
	is := &fakeIssues{
		proofs: []store.VerifyRunChange{{ID: changeID, IssueID: issueID, Status: domain.ChangeVerified, Steps: []string{"open the board"}}},
		byKey:  map[uuid.UUID]domain.Issue{issueID: {ID: issueID, Key: "gc-7", Title: "Move a card"}},
	}
	wr := &fakeWriter{}
	m := &Maintainer{Files: fakeFiles{".factory/verify/README.md": "x"},
		Service: &Service{Issues: is, Writer: wr, PublicURL: "https://frankie.example.org"}}
	if err := m.Maintain(t.Context(), uuid.New(), "acme/web", "main"); err != nil {
		t.Fatal(err)
	}
	if len(wr.wrote) != 1 || !strings.Contains(wr.wrote[0].Body, "### gc-7: Move a card") {
		t.Fatalf("wrote %+v", wr.wrote)
	}
	if len(is.marked) != 1 || is.marked[0] != changeID || is.markedIn != "gc-9" {
		t.Errorf("marked %v in %q", is.marked, is.markedIn)
	}
}

// frk-12: the issue of the button and the issue of the timer both ask for a
// comparison of the map with the whole code, not for the code that changed
// since the map was written.
func TestMaintainIssuesAskForTheWholeCode_frk12(t *testing.T) {
	check := func(t *testing.T, body string) {
		t.Helper()
		if strings.Contains(body, "changed since the map was last written") || !strings.Contains(body, "whole code") ||
			!strings.Contains(body, "everything matches") {
			t.Errorf("body = %s", body)
		}
	}
	t.Run("button", func(t *testing.T) {
		wr := &fakeWriter{}
		if _, err := (&Service{Issues: &fakeIssues{}, Writer: wr}).Open(t.Context(), uuid.New(), KindMaintain, "mihai"); err != nil {
			t.Fatal(err)
		}
		check(t, wr.wrote[0].Body)
	})
	t.Run("timer", func(t *testing.T) {
		wr := &fakeWriter{}
		m := &Maintainer{Files: fakeFiles{".factory/verify/README.md": "x"}, Service: &Service{Issues: &fakeIssues{}, Writer: wr}}
		if err := m.Maintain(t.Context(), uuid.New(), "acme/web", "main"); err != nil {
			t.Fatal(err)
		}
		if len(wr.wrote) != 1 {
			t.Fatalf("wrote %d issues", len(wr.wrote))
		}
		check(t, wr.wrote[0].Body)
	})
}
