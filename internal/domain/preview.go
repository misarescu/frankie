package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// PreviewStatus is where a preview environment stands (M20.1, D219, D260). A
// preview is a long-lived environment of one change request or of the change
// requests of one run, not the check of one head (PreviewCheckStatus).
type PreviewStatus string

// Preview statuses. Queued waits for room (the stage's maxPreviews); Deploying
// runs the driver (also for a new head of a ready preview); Ready serves its
// entry points; Failed kept its last deployment's error and is redeployed on a
// new head; Removing is being taken down; Removed is gone and kept as history.
const (
	PreviewQueued    PreviewStatus = "queued"
	PreviewDeploying PreviewStatus = "deploying"
	PreviewReady     PreviewStatus = "ready"
	PreviewFailed    PreviewStatus = "failed"
	PreviewRemoving  PreviewStatus = "removing"
	PreviewRemoved   PreviewStatus = "removed"
)

// PreviewStatuses lists every status, in the order a preview usually moves
// through them.
var PreviewStatuses = []PreviewStatus{PreviewQueued, PreviewDeploying, PreviewReady, PreviewFailed, PreviewRemoving, PreviewRemoved}

// previewTransitions is the table of moves CanMoveTo allows. Deploying back to
// queued is a driver that had no room after all; Removed is final.
var previewTransitions = map[PreviewStatus][]PreviewStatus{
	PreviewQueued:    {PreviewDeploying, PreviewRemoving, PreviewRemoved},
	PreviewDeploying: {PreviewReady, PreviewFailed, PreviewQueued, PreviewRemoving},
	PreviewReady:     {PreviewDeploying, PreviewRemoving},
	PreviewFailed:    {PreviewDeploying, PreviewRemoving},
	PreviewRemoving:  {PreviewRemoved},
	PreviewRemoved:   nil,
}

// Valid reports whether s is a known status.
func (s PreviewStatus) Valid() bool { return slices.Contains(PreviewStatuses, s) }

// Active reports whether the preview is not gone: it takes part in the stage's
// maxPreviews and owns its key and host.
func (s PreviewStatus) Active() bool { return s.Valid() && s != PreviewRemoved }

// Occupies reports whether the preview takes a place of the stage's maxPreviews:
// every active status but queued, which waits for one.
func (s PreviewStatus) Occupies() bool { return s.Active() && s != PreviewQueued }

// CanMoveTo reports whether a preview in status s may move to next.
func (s PreviewStatus) CanMoveTo(next PreviewStatus) bool {
	return slices.Contains(previewTransitions[s], next)
}

// PreviewRemoveReason is why a preview was taken down.
type PreviewRemoveReason string

// Remove reasons: merged and closed are its change requests' ends, ttl the
// time since the last push, evicted a person's removal (or room for another),
// config the project turning environments off or no longer deploying it.
const (
	PreviewRemovedMerged  PreviewRemoveReason = "merged"
	PreviewRemovedClosed  PreviewRemoveReason = "closed"
	PreviewRemovedTTL     PreviewRemoveReason = "ttl"
	PreviewRemovedEvicted PreviewRemoveReason = "evicted"
	PreviewRemovedConfig  PreviewRemoveReason = "config"
)

// Valid reports whether r is a known reason.
func (r PreviewRemoveReason) Valid() bool {
	switch r {
	case PreviewRemovedMerged, PreviewRemovedClosed, PreviewRemovedTTL, PreviewRemovedEvicted, PreviewRemovedConfig:
		return true
	}
	return false
}

// PreviewRole is what a repository is to a project's previews (D260): the
// entry point people open, deployed without an address of its own, or never
// deployed.
type PreviewRole string

// Preview roles.
const (
	PreviewRoleEntry    PreviewRole = "entry"
	PreviewRoleDeployed PreviewRole = "deployed"
	PreviewRoleNever    PreviewRole = "never"
)

// PreviewHead is the commit of one repository that a preview deploys or should
// deploy.
type PreviewHead struct {
	Repo string `json:"repo"`
	// Number is the change request whose head it is; 0 when Base is true.
	Number int    `json:"number,omitempty"`
	SHA    string `json:"sha"`
	// Role is PreviewRoleEntry or PreviewRoleDeployed.
	Role PreviewRole `json:"role"`
	// Base: the repository is deployed at its base branch's head, because the
	// change does not touch it.
	Base bool `json:"base,omitempty"`
	// Branch is the branch that holds SHA: the change request's source branch,
	// or the base branch when Base. The preview's suites check the commit out
	// from it (M20.1, D262).
	Branch string `json:"branch,omitempty"`
}

// PreviewEntry is one entry point of a preview: where people open it and the
// internal address Frankie proxies it to.
type PreviewEntry struct {
	// Name is the entry point's name from the stage's config (previewNameRE).
	Name string `json:"name"`
	Repo string `json:"repo"`
	// Host is the public host (PreviewHost); empty while the control plane has
	// no preview domain.
	Host string `json:"host,omitempty"`
	// Upstream is the internal URL, with {changeRequest} expanded.
	Upstream string `json:"upstream"`
}

// URL is the entry point's public address, empty without a host.
func (e PreviewEntry) URL() string {
	if e.Host == "" {
		return ""
	}
	return "https://" + e.Host
}

// Preview is a preview environment of the Postgres table previews (D260).
type Preview struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	// Key names it: "<project key prefix>-<anchor number>", or with the anchor's
	// repository slug when the anchor is not the project's primary. A DNS label.
	Key          string
	AnchorRepo   string
	AnchorNumber int
	// RunID groups the change requests of one run into one preview (D179); nil
	// for a change request no run opened.
	RunID  *uuid.UUID
	Status PreviewStatus
	// Desired is what the preview should run, Deployed what it runs.
	Desired  []PreviewHead
	Deployed []PreviewHead
	Entries  []PreviewEntry
	// DriverState is what the driver needs to take the preview down again.
	DriverState  json.RawMessage
	Error        string
	RemoveReason PreviewRemoveReason
	// LastPushAt moves forward when the head changes; ExpiresAt is when the idle
	// preview goes (LastPushAt plus the stage's ttl, or later when extended).
	LastPushAt time.Time
	ExpiresAt  time.Time
	QueuedAt   *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
	RemovedAt  *time.Time
}

// NeedsDeploy reports whether the preview runs something other than what it
// should: a deployed head differs from the desired one.
func (p Preview) NeedsDeploy() bool { return !PreviewHeadsEqual(p.Desired, p.Deployed) }

// Entry returns the entry point called name.
func (p Preview) Entry(name string) (PreviewEntry, bool) {
	for _, e := range p.Entries {
		if e.Name == name {
			return e, true
		}
	}
	return PreviewEntry{}, false
}

// PreviewHeadsEqual reports whether two sets of heads are the same deployment,
// whatever their order.
func PreviewHeadsEqual(a, b []PreviewHead) bool {
	if len(a) != len(b) {
		return false
	}
	less := func(x, y PreviewHead) int { return strings.Compare(x.Repo, y.Repo) }
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, less)
	slices.SortFunc(b, less)
	return slices.Equal(a, b)
}

// Limits of keys, entry point names and hosts: every host label is a DNS label.
const (
	maxDNSLabel = 63
	// MaxPreviewNameLength bounds an entry point's name (previewNameRE).
	MaxPreviewNameLength = 16
	// maxPreviewKeyLength leaves room for "-<name>" in a host label.
	maxPreviewKeyLength = maxDNSLabel - 1 - MaxPreviewNameLength
)

var (
	previewNameRE = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)
	nonLabelRE    = regexp.MustCompile(`[^a-z0-9]+`)
)

// ValidPreviewName reports whether n can name an entry point: a lowercase
// letter, then letters and digits, 16 characters at most.
func ValidPreviewName(n string) bool { return previewNameRE.MatchString(n) }

// reservedPreviewLabels are host labels no preview takes.
var reservedPreviewLabels = []string{"frankie", "www"}

// PreviewKey is the key of the preview whose anchor is change request number in
// the repository with the slug (its last path segment): "<prefix>-<number>" when
// primary, else "<prefix>-<slug>-<number>". It is a lowercase DNS label of at
// most 46 characters (so that every entry point's host label fits in 63), made
// by shortening the slug, and never one of reservedPreviewLabels.
func PreviewKey(prefix, repoSlug string, number int, primary bool) string {
	if prefix = dnsLabel(prefix); prefix == "" {
		prefix = "pr"
	}
	num := strconv.Itoa(number)
	if primary {
		return reservePreviewLabel(clip(prefix, maxPreviewKeyLength-len(num)-1) + "-" + num)
	}
	slug := dnsLabel(repoSlug)
	head := clip(prefix, maxPreviewKeyLength-len(num)-2)
	room := maxPreviewKeyLength - len(head) - len(num) - 2
	if room < 1 {
		return reservePreviewLabel(head + "-" + num)
	}
	slug = clip(slug, room)
	if slug == "" {
		return reservePreviewLabel(head + "-" + num)
	}
	return reservePreviewLabel(head + "-" + slug + "-" + num)
}

// PreviewSlug is the slug of a repository's full name for PreviewKey: the last
// path segment.
func PreviewSlug(fullName string) string {
	return fullName[strings.LastIndex(fullName, "/")+1:]
}

// PreviewHost is the public host of one entry point under domain, one label deep
// so that a single wildcard certificate covers it: "<key>.<domain>" for the
// first entry point, "<key>-<name>.<domain>" for the others. It is empty when
// the control plane has no preview domain.
func PreviewHost(key, name string, first bool, domain string) string {
	domain = strings.Trim(strings.ToLower(domain), ".")
	if domain == "" {
		return ""
	}
	if first {
		return key + "." + domain
	}
	return key + "-" + name + "." + domain
}

// ValidPreviewKey reports whether k is a key PreviewKey could have made: a DNS
// label of at most 46 characters, not a reserved one.
func ValidPreviewKey(k string) bool {
	return k != "" && len(k) <= maxPreviewKeyLength && k == dnsLabel(k) && !slices.Contains(reservedPreviewLabels, k)
}

// ValidatePreviewHost checks that host is a preview host under domain: one DNS
// label then the domain.
func ValidatePreviewHost(host, domain string) error {
	domain = strings.Trim(strings.ToLower(domain), ".")
	first, rest, ok := strings.Cut(host, ".")
	switch {
	case domain == "":
		return fmt.Errorf("preview host %q: no preview domain is set", host)
	case !ok || rest != domain:
		return fmt.Errorf("preview host %q is not under %s", host, domain)
	case first == "" || len(first) > maxDNSLabel || first != dnsLabel(first) || slices.Contains(reservedPreviewLabels, first):
		return fmt.Errorf("preview host %q: %q is not a preview label", host, first)
	}
	return nil
}

// dnsLabel lowercases s and keeps letters and digits, joining the pieces with
// single dashes.
func dnsLabel(s string) string {
	return strings.Trim(nonLabelRE.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func clip(s string, n int) string {
	if n < 0 {
		n = 0
	}
	if len(s) > n {
		s = s[:n]
	}
	return strings.Trim(s, "-")
}

func reservePreviewLabel(k string) string {
	if slices.Contains(reservedPreviewLabels, k) {
		return "pr-" + k
	}
	return k
}
