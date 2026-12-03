package registry

import (
	"context"
	"errors"
	"testing"

	"github.com/misarescu/frankie/internal/drivers"
)

// M17/D209: stage configuration is checked at save time, strictly.
func TestValidateConfig(t *testing.T) {
	cases := []struct {
		name, config string
		ok           bool
	}{
		{"minimal", `{"credential":"c","source":"ghcr.io/o/a","target":"ghcr.io/o/b"}`, true},
		{"full", `{"credential":"c","source":"ghcr.io/o/a","sourceTag":"{sha}","target":"localhost:5000/b","tags":["{version}","latest"]}`, true},
		{"no credential", `{"source":"ghcr.io/o/a","target":"ghcr.io/o/b"}`, false},
		{"unknown field", `{"credential":"c","source":"ghcr.io/o/a","target":"ghcr.io/o/b","x":1}`, false},
		{"no host", `{"credential":"c","source":"a","target":"ghcr.io/o/b"}`, false},
		{"uppercase repository", `{"credential":"c","source":"ghcr.io/O/a","target":"ghcr.io/o/b"}`, false},
		{"bad tag", `{"credential":"c","source":"ghcr.io/o/a","target":"ghcr.io/o/b","tags":["a b"]}`, false},
		{"duplicate tag", `{"credential":"c","source":"ghcr.io/o/a","target":"ghcr.io/o/b","tags":["x","x"]}`, false},
		{"not an object", `[]`, false},
	}
	d := New(nil, nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := d.ValidateConfig(context.Background(), []byte(tc.config))
			if (err == nil) != tc.ok {
				t.Errorf("err = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && !errors.Is(err, drivers.ErrInvalidConfig) {
				t.Errorf("err %v does not wrap ErrInvalidConfig", err)
			}
		})
	}
}

func TestRender(t *testing.T) {
	v := tagValues{Version: "v1.2.3", SHA: testSHA}
	for tmpl, want := range map[string]string{"{version}": "v1.2.3", "sha-{short}": "sha-0123456", "{sha}": testSHA, "latest": "latest"} {
		if got, _ := v.render(tmpl); got != want {
			t.Errorf("render(%q) = %q, want %q", tmpl, got, want)
		}
	}
	if !moving("latest") || moving("sha-{short}") {
		t.Error("moving misjudges a template")
	}
}
