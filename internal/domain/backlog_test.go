package domain

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// D227: the backlog's actions change drafts only.
func TestCheckDraft(t *testing.T) {
	if err := CheckDraft(Issue{Key: "gc-1", Status: IssueDraft}); err != nil {
		t.Fatalf("a draft: %v", err)
	}
	for _, st := range []IssueStatus{IssueRefining, IssueReady, IssueRunning, IssueMerged, IssueCanceled} {
		if err := CheckDraft(Issue{Key: "gc-1", Status: st}); !errors.Is(err, ErrNotADraft) {
			t.Errorf("%s: err = %v, want ErrNotADraft", st, err)
		}
	}
}

// D227: merging duplicates keeps the oldest draft and closes the others.
func TestDuplicates(t *testing.T) {
	p := uuid.New()
	d := func(n int, key string) Issue {
		return Issue{ID: uuid.New(), ProjectID: p, Number: n, Key: key, Title: "t" + key, Status: IssueDraft}
	}
	a, b, c := d(25, "gc-25"), d(21, "gc-21"), d(30, "gc-30")
	kept, dups, err := Duplicates([]Issue{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	if kept.Key != "gc-21" || len(dups) != 2 || dups[0].Key != "gc-25" || dups[1].Key != "gc-30" {
		t.Fatalf("kept %s, dups %v", kept.Key, dups)
	}

	if _, _, err := Duplicates([]Issue{a}); !errors.Is(err, ErrNotADraft) {
		t.Errorf("one draft: %v", err)
	}
	if _, _, err := Duplicates([]Issue{a, a}); !errors.Is(err, ErrNotADraft) {
		t.Errorf("the same draft twice: %v", err)
	}
	ready := d(40, "gc-40")
	ready.Status = IssueReady
	if _, _, err := Duplicates([]Issue{a, ready}); !errors.Is(err, ErrNotADraft) {
		t.Errorf("a ready issue: %v", err)
	}
	other := d(41, "oth-1")
	other.ProjectID = uuid.New()
	if _, _, err := Duplicates([]Issue{a, other}); !errors.Is(err, ErrNotADraft) {
		t.Errorf("two projects: %v", err)
	}
}

func TestDuplicateTexts(t *testing.T) {
	kept := Issue{Key: "gc-21", Title: "Export shelves as CSV"}
	if got := DuplicateReason(kept); got != "Duplicate of gc-21 (Export shelves as CSV), merged from the backlog." {
		t.Errorf("reason = %q", got)
	}
	c := DuplicatesComment([]Issue{{Key: "gc-25", Title: "Export shelves to CSV file", Spec: "  One file per shelf. "}, {Key: "gc-30", Title: "CSV"}})
	for _, want := range []string{"### gc-25: Export shelves to CSV file", "One file per shelf.", "### gc-30: CSV"} {
		if !strings.Contains(c, want) {
			t.Errorf("comment lacks %q:\n%s", want, c)
		}
	}
}
