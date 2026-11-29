package flagd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// document is a flagd flag definition file: a JSON object whose `flags` member
// maps each flag's key to its definition. Everything else in it, other flags
// and other top-level keys such as $schema and $evaluators, stays as read.
type document struct {
	top   map[string]any
	flags map[string]any
}

// parseDocument reads a flag definition file, with numbers as written.
func parseDocument(content []byte) (*document, error) {
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.UseNumber()
	var top map[string]any
	if err := dec.Decode(&top); err != nil || top == nil {
		return nil, errors.New("flag file is not a JSON object")
	}
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("flag file has more than one JSON value")
	}
	d := &document{top: top, flags: map[string]any{}}
	if v, ok := top["flags"]; ok {
		flags, isObject := v.(map[string]any)
		if !isObject {
			return nil, errors.New("flag file's flags is not an object")
		}
		d.flags = flags
	}
	return d, nil
}

// get returns the definition of the flag, and whether the file has the flag.
func (d *document) get(key string) (map[string]any, bool) {
	def, ok := d.flags[key].(map[string]any)
	return def, ok
}

// set puts def as the flag's definition; nil removes the flag.
func (d *document) set(key string, def map[string]any) {
	if def == nil {
		delete(d.flags, key)
	} else {
		d.flags[key] = def
	}
}

// render writes the file: two-space indented JSON with sorted keys, so the
// same document always produces the same bytes.
func (d *document) render() ([]byte, error) {
	d.top["flags"] = d.flags
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(d.top); err != nil {
		return nil, fmt.Errorf("flagd: encode the flag file: %w", err)
	}
	return buf.Bytes(), nil
}

// same reports whether two definitions are the same JSON.
func same(a, b map[string]any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}
