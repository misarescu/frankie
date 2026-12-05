package flux

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/misarescu/frankie/internal/drivers/gitops"
)

// previewEntry is one change request's preview in the inputs file (D125):
// the inputs the GitOps repository's ResourceSet renders a preview from.
// Values are strings, which ResourceSet templates take as they are.
type previewEntry struct {
	ChangeRequest string `json:"changeRequest"`
	Tag           string `json:"tag"`
	SHA           string `json:"sha"`
	// Slot is the preview's number among those running, 0 to maxPreviews - 1,
	// unique among the entries: a template derives what must differ between
	// previews but cannot be named after the change request, such as a
	// cluster-wide NodePort (D131). Entries written before slots have none.
	Slot string `json:"slot,omitempty"`
	// Key is the preview environment's key, a DNS label, and Hosts the public
	// host of each entry the environment serves, by entry name (M20.1, D261).
	Key   string            `json:"key,omitempty"`
	Hosts map[string]string `json:"hosts,omitempty"`
	// Repos is the image tag and commit of each repository the environment
	// deploys, only when it deploys more than one (M20.1, D261); Tag and SHA
	// stay the anchor's.
	Repos []entryRepo `json:"repos,omitempty"`
}

// entryRepo is one repository's deployment in a multi-repository entry.
type entryRepo struct {
	Repo string `json:"repo"`
	Tag  string `json:"tag"`
	SHA  string `json:"sha"`
}

// same reports whether two entries deploy the same thing under the same key
// and hosts, slot aside.
func (e previewEntry) same(o previewEntry) bool {
	e.Slot, o.Slot = "", ""
	return reflect.DeepEqual(e, o)
}

// number is the entry's change request number.
func (e previewEntry) number() int {
	n, _ := strconv.Atoi(e.ChangeRequest)
	return n
}

var (
	shaRE  = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	keyRE  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,48}[a-z0-9])?$`)
	nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	hostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	slotRE = regexp.MustCompile(`^[0-9]$`) // maxPreviews is at most 10
)

// check rejects an entry the driver would not have written: its values end up
// in the manifests the ResourceSet renders.
func (e previewEntry) check() error {
	n, err := strconv.Atoi(e.ChangeRequest)
	switch {
	case err != nil || n < 1 || strconv.Itoa(n) != e.ChangeRequest:
		return fmt.Errorf("changeRequest %q is not a change request number", e.ChangeRequest)
	case !gitops.TagRE.MatchString(e.Tag):
		return fmt.Errorf("entry %s: tag %q is not an image tag", e.ChangeRequest, e.Tag)
	case !shaRE.MatchString(e.SHA):
		return fmt.Errorf("entry %s: sha %q is not a commit", e.ChangeRequest, e.SHA)
	case e.Slot != "" && !slotRE.MatchString(e.Slot):
		return fmt.Errorf("entry %s: slot %q is not a slot", e.ChangeRequest, e.Slot)
	case e.Key != "" && !keyRE.MatchString(e.Key):
		return fmt.Errorf("entry %s: key %q is not a DNS label", e.ChangeRequest, e.Key)
	}
	for name, host := range e.Hosts {
		if !nameRE.MatchString(name) || !hostRE.MatchString(host) {
			return fmt.Errorf("entry %s: host %q of %q is not a host", e.ChangeRequest, host, name)
		}
	}
	for i, r := range e.Repos {
		switch {
		case !repoRE.MatchString(r.Repo):
			return fmt.Errorf("entry %s: repo %q is not a repository", e.ChangeRequest, r.Repo)
		case !gitops.TagRE.MatchString(r.Tag):
			return fmt.Errorf("entry %s: tag %q of %s is not an image tag", e.ChangeRequest, r.Tag, r.Repo)
		case !shaRE.MatchString(r.SHA):
			return fmt.Errorf("entry %s: sha %q of %s is not a commit", e.ChangeRequest, r.SHA, r.Repo)
		case slices.ContainsFunc(e.Repos[:i], func(o entryRepo) bool { return o.Repo == r.Repo }):
			return fmt.Errorf("entry %s: repo %s is listed twice", e.ChangeRequest, r.Repo)
		}
	}
	return nil
}

// freeSlot is the lowest slot below limit that none of entries holds; there is
// one whenever fewer than limit entries hold slots.
func freeSlot(entries []previewEntry, limit int) string {
	for s := range limit {
		slot := strconv.Itoa(s)
		if !slices.ContainsFunc(entries, func(e previewEntry) bool { return e.Slot == slot }) {
			return slot
		}
	}
	return ""
}

// inputsFile is the file the flux-preview driver writes: a ResourceSet
// document (a patch over the repository's ResourceSet) whose spec.inputs are
// the entries. The driver rewrites it whole, keeping its leading comment and
// every field but spec.inputs.
type inputsFile struct {
	header  string
	doc     map[string]any
	entries []previewEntry
}

// parseInputs reads an inputs file.
func parseInputs(content []byte) (inputsFile, error) {
	var f inputsFile
	lines := strings.SplitAfter(string(content), "\n")
	i := 0
	for ; i < len(lines); i++ {
		if t := strings.TrimSpace(lines[i]); t != "" && !strings.HasPrefix(t, "#") {
			break
		}
	}
	f.header = strings.Join(lines[:i], "")
	if err := yaml.Unmarshal(content, &f.doc); err != nil {
		return inputsFile{}, fmt.Errorf("flux-preview: inputs file: %w", err)
	}
	if f.doc["kind"] != "ResourceSet" {
		return inputsFile{}, errors.New("flux-preview: the inputs file is not a ResourceSet")
	}
	spec, ok := f.doc["spec"].(map[string]any)
	if !ok {
		return inputsFile{}, errors.New("flux-preview: the inputs file has no spec")
	}
	raw, err := json.Marshal(spec["inputs"])
	if err != nil {
		return inputsFile{}, fmt.Errorf("flux-preview: inputs: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f.entries); err != nil {
		return inputsFile{}, fmt.Errorf("flux-preview: inputs: %w", err)
	}
	seen, slots := map[int]bool{}, map[string]bool{}
	for _, e := range f.entries {
		if err := e.check(); err != nil {
			return inputsFile{}, fmt.Errorf("flux-preview: inputs: %w", err)
		}
		if seen[e.number()] {
			return inputsFile{}, fmt.Errorf("flux-preview: inputs: two entries for change request %s", e.ChangeRequest)
		}
		seen[e.number()] = true
		if e.Slot != "" && slots[e.Slot] {
			return inputsFile{}, fmt.Errorf("flux-preview: inputs: two entries in slot %s", e.Slot)
		}
		slots[e.Slot] = true
	}
	return f, nil
}

// entry returns change request n's entry.
func (f inputsFile) entry(n int) (previewEntry, bool) {
	i := slices.IndexFunc(f.entries, func(e previewEntry) bool { return e.number() == n })
	if i < 0 {
		return previewEntry{}, false
	}
	return f.entries[i], true
}

// render writes the file with entries in place of its own, ordered by change
// request; it reads the result back to check it says exactly that.
func (f inputsFile) render(entries []previewEntry) ([]byte, error) {
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b previewEntry) int { return a.number() - b.number() })
	if entries == nil {
		entries = []previewEntry{}
	}
	spec := f.doc["spec"].(map[string]any)
	spec["inputs"] = entries
	defer func() { spec["inputs"] = f.entries }()
	body, err := yaml.Marshal(f.doc)
	if err != nil {
		return nil, fmt.Errorf("flux-preview: inputs file: %w", err)
	}
	out := append([]byte(f.header), body...)
	back, err := parseInputs(out)
	if err != nil {
		return nil, fmt.Errorf("flux-preview: the written inputs file does not read back: %w", err)
	}
	if !slices.EqualFunc(back.entries, entries, func(a, b previewEntry) bool { return reflect.DeepEqual(a, b) }) {
		return nil, fmt.Errorf("flux-preview: the written inputs file reads back as %v", back.entries)
	}
	return out, nil
}

// replace is the entries with e in place of the one for its change request.
func (f inputsFile) replace(e previewEntry) []previewEntry {
	out := slices.DeleteFunc(slices.Clone(f.entries), func(o previewEntry) bool { return o.number() == e.number() })
	return append(out, e)
}
