package snapshot

import (
	"errors"
	"testing"

	"github.com/misarescu/frankie/internal/config"
)

// M12 (D151, D158): a project with a preview stage is checked by default; it
// can ask for a person's go-ahead or turn the checks off, and a project
// without a preview stage has none to check in.
func TestResolvePreviewCheck(t *testing.T) {
	ds := previewDrivers(t)
	files := func(settings string) *repo {
		return &repo{files: map[string]string{".factory/config.yaml": settings + previewStages}}
	}
	for _, tt := range []struct {
		name, settings, mode string
		want                 bool
	}{
		{"default is auto", "", config.PreviewChecksAuto, true},
		{"auto", "previewChecks: auto\n", config.PreviewChecksAuto, true},
		{"human", "previewChecks: human\n", config.PreviewChecksHuman, true},
		{"off", "previewChecks: off\n", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pc, ok, err := ResolvePreviewCheck(t.Context(), files(tt.settings), "acme/app", "main", ds)
			if err != nil || ok != tt.want {
				t.Fatalf("= %+v, %v, %v; want %v", pc, ok, err, tt.want)
			}
			if ok && (pc.Mode != tt.mode || pc.Stage.Name != "preview" || pc.Stage.URLFor(7) != "http://previews.example/pr-7" || pc.BaseSHA != baseSHA) {
				t.Errorf("check = %+v", pc)
			}
		})
	}

	for name, settings := range map[string]string{"no config": "", "no stages": "workflow: default-build\n"} {
		r := &repo{files: map[string]string{}}
		if settings != "" {
			r.files[".factory/config.yaml"] = settings
		}
		if _, ok, err := ResolvePreviewCheck(t.Context(), r, "acme/app", "main", ds); ok || err != nil {
			t.Errorf("%s: %v, %v; want no check", name, ok, err)
		}
	}
	releaseOnly := &repo{files: map[string]string{".factory/config.yaml": "stages: [{name: staging, driver: flux, url: http://stg}]\n"}}
	if _, ok, err := ResolvePreviewCheck(t.Context(), releaseOnly, "acme/app", "main", ds); ok || err != nil {
		t.Errorf("no preview stage: %v, %v; want no check", ok, err)
	}

	// A project the repo must fix is the repo's; a failed read, and no drivers, are not.
	if _, _, err := ResolvePreviewCheck(t.Context(), &repo{files: map[string]string{".factory/config.yaml": "previewChecks: sometimes\n"}}, "acme/app", "main", ds); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad value: %v; want ErrInvalid", err)
	}
	bad := &repo{files: map[string]string{".factory/config.yaml": "stages: [{name: preview, driver: flux-preview, gate: human}]\n"}}
	if _, _, err := ResolvePreviewCheck(t.Context(), bad, "acme/app", "main", ds); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid preview stage: %v; want ErrInvalid", err)
	}
	broken := &repo{files: map[string]string{}, broken: map[string]bool{".factory/config.yaml": true}}
	if _, _, err := ResolvePreviewCheck(t.Context(), broken, "acme/app", "main", ds); err == nil || errors.Is(err, ErrInvalid) {
		t.Errorf("failed read: %v; want an error that is not the project's", err)
	}
	if _, _, err := ResolvePreviewCheck(t.Context(), files(""), "acme/app", "main", nil); err == nil || errors.Is(err, ErrInvalid) {
		t.Errorf("no drivers: %v; want an error that is not the project's", err)
	}
	// An unconfigured project with turned-off checks needs no drivers.
	if _, ok, err := ResolvePreviewCheck(t.Context(), files("previewChecks: off\n"), "acme/app", "main", nil); ok || err != nil {
		t.Errorf("off without drivers: %v, %v", ok, err)
	}
}
