package flagd

import (
	"strings"
	"testing"
)

const flagFile = `{
  "$schema": "https://flagd.dev/schema/v0/flags.json",
  "flags": {
    "old-thing": {"state": "ENABLED", "variants": {"on": true, "off": false}, "defaultVariant": "on", "targeting": {"if": [{"<": [{"var": "n"}, 1.50]}, "on", "off"]}},
    "a&b": {"state": "DISABLED", "variants": {"on": true}, "defaultVariant": "on"}
  },
  "$evaluators": {"internal": {"in": [1, [1]]}}
}`

// M13, D160: editing the file keeps every other flag and top-level key and
// writes the same bytes for the same document.
func TestDocument(t *testing.T) {
	d, err := parseDocument([]byte(flagFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.get("new-ui"); ok {
		t.Fatal("a flag the file lacks")
	}
	d.set("new-ui", map[string]any{"state": "ENABLED"})
	out, err := d.render()
	if err != nil {
		t.Fatal(err)
	}
	again, err := parseDocument(out)
	if err != nil {
		t.Fatal(err)
	}
	out2, err := again.render()
	if err != nil || string(out) != string(out2) {
		t.Errorf("rendering twice differs (%v):\n%s\n%s", err, out, out2)
	}
	for _, want := range []string{`"$schema": "https://flagd.dev/schema/v0/flags.json"`, `"$evaluators"`, `"old-thing"`, `"a&b"`, `1.50`, `"new-ui"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the file lost %s:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(string(out), "}\n") || strings.Contains(string(out), `\u0026`) {
		t.Errorf("file = %q", out)
	}

	d.set("new-ui", nil)
	if _, ok := d.get("new-ui"); ok {
		t.Error("removed flag still there")
	}
}

func TestParseDocument(t *testing.T) {
	d, err := parseDocument([]byte(`{"$schema":"x"}`))
	if err != nil {
		t.Fatalf("a file without flags = %v", err)
	}
	d.set("a", map[string]any{"state": "ENABLED"})
	if out, err := d.render(); err != nil || !strings.Contains(string(out), `"flags"`) || !strings.Contains(string(out), `"$schema"`) {
		t.Errorf("render = %s, %v", out, err)
	}
	for name, content := range map[string]string{
		"empty":         ``,
		"not an object": `[]`,
		"null":          `null`,
		"flags a list":  `{"flags":[]}`,
		"two values":    `{} {}`,
		"not json":      `flags:`,
	} {
		if _, err := parseDocument([]byte(content)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestSame(t *testing.T) {
	a := map[string]any{"x": []any{1, "b"}, "y": true}
	b := map[string]any{"y": true, "x": []any{1, "b"}}
	if !same(a, b) || same(a, map[string]any{"y": false}) {
		t.Error("same compares by content")
	}
}
