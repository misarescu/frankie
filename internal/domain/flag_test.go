package domain

import (
	"strings"
	"testing"
)

// D159: the flag an issue ships behind is the first `Flag: <key>` line of its text.
func TestExtractFlag(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{"first line", "Flag: new-ui\n\nRedesign the shelf.", "new-ui"},
		{"later line", "Redesign the shelf.\n\nFlag: new-ui\nMore text.", "new-ui"},
		{"backticks", "Flag: `new-ui`", "new-ui"},
		{"case and spaces", "  flag:   new-ui  ", "new-ui"},
		{"crlf", "Flag: new-ui\r\nbody", "new-ui"},
		{"first of two", "Flag: one\nFlag: two", "one"},
		{"no line", "Redesign the shelf with a flag: soon", ""},
		{"inside a sentence", "The Flag: new-ui is nice", ""},
		{"not a key", "Flag: New UI", ""},
		{"first line invalid wins over a later valid one", "Flag: New UI\nFlag: new-ui", ""},
		{"too long", "Flag: a" + strings.Repeat("b", 63), ""},
		{"empty", "Flag:", ""},
		{"digit first", "Flag: 1st", ""},
	}
	for _, tt := range tests {
		if got := ExtractFlag(tt.text); got != tt.want {
			t.Errorf("%s: ExtractFlag = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestParseFlagKey(t *testing.T) {
	for _, ok := range []string{"a", "new-ui", "x1-2-y"} {
		if _, err := ParseFlagKey(ok); err != nil {
			t.Errorf("ParseFlagKey(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "New", "1a", "-a", "a_b", "a b", "a.b"} {
		if _, err := ParseFlagKey(bad); err == nil {
			t.Errorf("ParseFlagKey(%q) accepted", bad)
		}
	}
}

// D159: bugs have no flag, whatever their text says.
func TestFlagFor(t *testing.T) {
	if got := FlagFor(IssueBug, "new-ui"); got != "" {
		t.Errorf("a bug's flag = %q, want none", got)
	}
	for _, typ := range []IssueType{IssueStory, IssueTask, IssueEpic} {
		if got := FlagFor(typ, "new-ui"); got != "new-ui" {
			t.Errorf("%s flag = %q", typ, got)
		}
	}
}

// D159, D214: on a project with flags on, a leaf that is not a bug needs a flag,
// whatever its type label, unless it is labelled no-flag.
func TestIssueMissingFlag(t *testing.T) {
	tests := []struct {
		name        string
		is          Issue
		enabled     bool
		hasChildren bool
		want        bool
	}{
		{"task without a flag", Issue{Type: IssueTask}, true, false, true},
		{"story without a flag", Issue{Type: IssueStory}, true, false, true},
		{"task with a flag", Issue{Type: IssueTask, FlagName: "new-ui"}, true, false, false},
		{"no-flag label", Issue{Type: IssueTask, Labels: []string{"factory", LabelNoFlag}}, true, false, false},
		{"flags off", Issue{Type: IssueTask}, false, false, false},
		{"bug", Issue{Type: IssueBug}, true, false, false},
		{"generic issue without a flag", Issue{Type: IssueGeneric}, true, false, true},
		{"generic issue with a flag", Issue{Type: IssueGeneric, FlagName: "new-ui"}, true, false, false},
		{"epic with no children is a leaf", Issue{Type: IssueEpic}, true, false, true},
		{"story that only groups tasks", Issue{Type: IssueStory}, true, true, false},
		{"generic issue that groups others", Issue{Type: IssueGeneric}, true, true, false},
		{"bug that groups others", Issue{Type: IssueBug}, true, true, false},
	}
	for _, tt := range tests {
		if got := tt.is.MissingFlag(tt.enabled, tt.hasChildren); got != tt.want {
			t.Errorf("%s: MissingFlag = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestRolloutStateOrder(t *testing.T) {
	order := []RolloutState{RolloutOff, RolloutInternal, RolloutTestPool, RolloutPercentage, RolloutFull}
	for i, s := range order {
		if !s.Valid() || s.Rank() != i {
			t.Errorf("%s: valid %v, rank %d, want %d", s, s.Valid(), s.Rank(), i)
		}
		for j, o := range order {
			if got := s.Before(o); got != (i < j) {
				t.Errorf("%s.Before(%s) = %v", s, o, got)
			}
		}
	}
	if RolloutState("half").Valid() || RolloutState("half").Rank() != -1 {
		t.Error("an unknown rollout state is valid")
	}
}
