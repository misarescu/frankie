package domain

import (
	"strings"
	"testing"
)

const goodVerifyFinding = `{"fingerprint":"cover-overlaps-title","title":"Cover overlaps the title","feature":"books","journey":"open a book",
"steps":["open /books/1"],"expected":"the title is readable","actual":"the cover hides it","evidence":["e1"],"severity":"medium"}`

func verifyReportJSON(journey, finding, uncovered string) []byte {
	return []byte(`{"journeys":[` + journey + `],"findings":[` + finding + `],"uncovered":[` + uncovered + `],"summary":"walked the map"}`)
}

func TestParseVerifyReport(t *testing.T) { // M20, D246
	const passed = `{"feature":"books","journey":"open a book","status":"passed"}`
	const failed = `{"feature":"books","journey":"open a book","status":"failed","notes":"see finding"}`
	const unsure = `{"feature":"books","journey":"open a book","status":"inconclusive"}`
	const gap = `{"feature":"admin","reason":"no admin credential"}`
	tests := []struct {
		name string
		raw  []byte
		want VerifyRunStatus
	}{
		{"all passed", verifyReportJSON(passed, "", ""), VerifyPassed},
		{"a finding fails the run", verifyReportJSON(failed, goodVerifyFinding, ""), VerifyFailed},
		{"a finding fails it even if the journey passed", verifyReportJSON(passed, goodVerifyFinding, gap), VerifyFailed},
		{"uncovered without a failure is inconclusive", verifyReportJSON(passed, "", gap), VerifyInconclusive},
		{"an undecided journey is inconclusive", verifyReportJSON(unsure, "", ""), VerifyInconclusive},
		{"a failed journey with no finding still fails", verifyReportJSON(failed, "", ""), VerifyFailed},
		{"nothing walked, nothing found", verifyReportJSON("", "", ""), VerifyPassed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ParseVerifyReport(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if got := r.Status(); got != tc.want {
				t.Errorf("Status = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestParseVerifyReportRejects(t *testing.T) { // M20, D246
	const passed = `{"feature":"books","journey":"open a book","status":"passed"}`
	bad := func(field, to string) string { return strings.Replace(goodVerifyFinding, field, to, 1) }
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{"not json", []byte("done"), "verify report"},
		{"unknown field", []byte(`{"journeys":[],"findings":[],"uncovered":[],"summary":"s","extra":1}`), "extra"},
		{"trailing data", []byte(`{"journeys":[],"findings":[],"uncovered":[],"summary":"s"} {}`), "trailing"},
		{"no summary", []byte(`{"journeys":[],"findings":[],"uncovered":[],"summary":" "}`), "summary"},
		{"unknown journey status", verifyReportJSON(`{"feature":"f","journey":"j","status":"ok"}`, "", ""), "status"},
		{"journey without feature", verifyReportJSON(`{"feature":"","journey":"j","status":"passed"}`, "", ""), "feature"},
		{"bad fingerprint", verifyReportJSON(passed, bad("cover-overlaps-title", "Cover Overlaps"), ""), "fingerprint"},
		{"short fingerprint", verifyReportJSON(passed, bad("cover-overlaps-title", "ab"), ""), "fingerprint"},
		{"duplicate fingerprint", verifyReportJSON(passed, goodVerifyFinding+","+goodVerifyFinding, ""), "one finding per fingerprint"},
		{"unknown severity", verifyReportJSON(passed, bad(`"medium"`, `"urgent"`), ""), "severity"},
		{"no steps", verifyReportJSON(passed, bad(`["open /books/1"]`, `[]`), ""), "steps"},
		{"blank step", verifyReportJSON(passed, bad(`["open /books/1"]`, `[" "]`), ""), "steps[0]"},
		{"no expected", verifyReportJSON(passed, bad(`"the title is readable"`, `""`), ""), "expected"},
		{"empty evidence id", verifyReportJSON(passed, bad(`["e1"]`, `[""]`), ""), "evidence[0]"},
		{"uncovered without a reason", verifyReportJSON(passed, "", `{"feature":"admin","reason":""}`), "reason"},
		{"too many findings", verifyReportJSON(passed, strings.Repeat(goodVerifyFinding+",", maxVerifyFindings)+goodVerifyFinding, ""), "findings"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseVerifyReport(tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

func TestVerifyStatusesAndKinds(t *testing.T) { // M20, D247
	for s, want := range map[VerifyRunStatus]bool{VerifyQueued: false, VerifyRunning: false, VerifyPassed: true, VerifyFailed: true,
		VerifyInconclusive: true, VerifyError: true, "weird": false} {
		if got := s.Terminal(); got != want {
			t.Errorf("%s.Terminal() = %v, want %v", s, got, want)
		}
	}
	for k, want := range map[EvidenceKind]bool{EvidenceScreenshot: true, EvidenceResponse: true, EvidenceLog: true, EvidenceOther: true, "video": false} {
		if got := k.Valid(); got != want {
			t.Errorf("%s.Valid() = %v, want %v", k, got, want)
		}
	}
	if !ValidVerifyFingerprint("book-cover") || ValidVerifyFingerprint("Book Cover") {
		t.Error("ValidVerifyFingerprint")
	}
}
