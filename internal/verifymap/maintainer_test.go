package verifymap

import (
	"context"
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
