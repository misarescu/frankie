package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Feature flags (D159, docs/spec/06-delivery.md): an issue names the flag its
// change ships behind, the project turns flags on in `.factory/config.yaml`,
// and the factory keeps a Flag row per flag as its index.

// LabelNoFlag exempts a story or task from naming a flag on a project that
// has flags on: work that cannot be flagged, such as the flag setup itself.
const LabelNoFlag = "no-flag"

// LabelFlagCleanup marks the issue Frankie opens to remove a flag that stayed
// at full (D163). Issues carrying it run the built-in flag-cleanup workflow.
const LabelFlagCleanup = "flag-cleanup"

// LabelConfigChange marks the issue Frankie opens when a person saves a
// change to a project's workflows or roles in the UI (D169). Issues carrying
// it run the built-in config-change workflow.
const LabelConfigChange = "config-change"

// LabelVerifyMap and LabelVerifyMaintain mark the issues Frankie writes to
// write and to keep a project's Verify feature map (M20, D251). Issues carrying
// them run the built-in verify-map and verify-maintain workflows.
const (
	LabelVerifyMap      = "verify-map"
	LabelVerifyMaintain = "verify-maintain"
)

// Days a flag stays at full before its cleanup issue opens (D154).
const (
	DefaultFlagCleanupDays = 14
	MaxFlagCleanupDays     = 365
)

// FlagKey names a flag: lowercase letters, digits and dashes, starting with a
// letter. It is the key in the flag file and in the OpenFeature SDKs.
type FlagKey string

var flagKeyRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// ParseFlagKey checks a flag key.
func ParseFlagKey(s string) (FlagKey, error) {
	if !flagKeyRE.MatchString(s) {
		return "", fmt.Errorf("flag key %q must be lowercase letters, digits and dashes, starting with a letter, at most 63 characters", s)
	}
	return FlagKey(s), nil
}

// ValidFlagKey reports whether s is a flag key.
func ValidFlagKey(s string) bool { return flagKeyRE.MatchString(s) }

var flagLineRE = regexp.MustCompile(`(?mi)^[ \t]*flag:[ \t]*(.*?)[ \t]*\r?$`)

// ExtractFlag reads the flag an issue's text names: the value of its first
// `Flag: <key>` line (backticks around it are allowed). It is "" when there is
// no such line or its value is not a flag key.
func ExtractFlag(text string) string {
	m := flagLineRE.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	key := strings.Trim(m[1], "`")
	if !ValidFlagKey(key) {
		return ""
	}
	return key
}

// FlagFor is the flag an issue of type t keeps: a bug has none (D159).
func FlagFor(t IssueType, flag string) string {
	if t == IssueBug {
		return ""
	}
	return flag
}

// MissingFlag reports whether an issue that runs on a project with flags on
// lacks the flag it needs: a leaf that is not a bug (parents only group their
// children, D62; D214), has no flag and is not labelled no-flag.
func (i Issue) MissingFlag(flagsEnabled, hasChildren bool) bool {
	return flagsEnabled && !hasChildren && i.Type != IssueBug &&
		i.FlagName == "" && !slices.Contains(i.Labels, LabelNoFlag)
}

// RolloutState is how far a flag is rolled out, in order.
type RolloutState string

// Rollout states, from least to most exposed.
const (
	RolloutOff        RolloutState = "off"
	RolloutInternal   RolloutState = "internal"
	RolloutTestPool   RolloutState = "test_pool"
	RolloutPercentage RolloutState = "percentage"
	RolloutFull       RolloutState = "full"
)

var rolloutOrder = []RolloutState{RolloutOff, RolloutInternal, RolloutTestPool, RolloutPercentage, RolloutFull}

// Valid reports whether s is a rollout state.
func (s RolloutState) Valid() bool { return slices.Contains(rolloutOrder, s) }

// Rank is the state's place in the rollout, from 0 (off); -1 for an unknown state.
func (s RolloutState) Rank() int { return slices.Index(rolloutOrder, s) }

// Before reports whether s is less exposed than o.
func (s RolloutState) Before(o RolloutState) bool { return s.Rank() < o.Rank() }

// ProjectSettingChange is one change to a project's settings made in the UI
// (D154, D159), with the signed-in person who made it.
type ProjectSettingChange struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	Setting   string
	OldValue  string
	NewValue  string
	ChangedBy string
	CreatedAt time.Time
}

// Flag is the factory's index of one feature flag (D159); its definition is
// the flag file in the GitOps repository.
type Flag struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	Key       FlagKey
	// IssueID is the issue that named the flag; ReleaseID the release that
	// introduced it, nil until one does.
	IssueID   uuid.UUID
	ReleaseID *uuid.UUID
	State     RolloutState
	// Percentage is 1 to 99 in the percentage state, else 0.
	Percentage int
	// AtFullSince is when the flag reached full; it starts its cleanup clock (D154).
	AtFullSince *time.Time
	// HeldReason is why the rollout waits: a rejected or timed-out step.
	HeldReason string
	// CleanupIssueID is the issue opened to remove the flag.
	CleanupIssueID *uuid.UUID
	// CleanupIssueRef is the provider's reference to that issue from the
	// moment it is opened, before intake has synced it (D163); "" until then.
	CleanupIssueRef string
	// Stage is the rollout stage as it stood when the flag was introduced.
	Stage     json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}
