package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Triage settings of a project (D220, D270): `triage` in .factory/config.yaml.
const (
	TriageOff     = "off"     // the default: issues run the workflow the project selects
	TriageAuto    = "auto"    // triage picks, and the run proceeds with the pick
	TriageConfirm = "confirm" // triage picks, and a person confirms or overrides it first
)

// TriageState is where an issue's triage is (D270).
type TriageState string

// Triage states. running and awaiting hold the issue back; picked, confirmed,
// overridden and failed end the triage and say how the workflow came to be:
// picked by triage (mode auto), confirmed or overridden by a person (mode
// confirm), or failed, in which case the issue runs the workflow it would have
// run without triage. canceled ends an awaiting triage with no workflow: the
// issue was canceled before a person decided (D280).
const (
	TriageRunning    TriageState = "running"
	TriageAwaiting   TriageState = "awaiting"
	TriagePicked     TriageState = "picked"
	TriageConfirmed  TriageState = "confirmed"
	TriageOverridden TriageState = "overridden"
	TriageFailed     TriageState = "failed"
	TriageCanceled   TriageState = "canceled"
)

// Decided reports whether the triage has ended: the issue may run, with
// TriageDecision.Workflow.
func (s TriageState) Decided() bool {
	switch s {
	case TriagePicked, TriageConfirmed, TriageOverridden, TriageFailed:
		return true
	}
	return false
}

// TriageCandidate is a workflow triage may pick, with the description it reads.
type TriageCandidate struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// TriageDecision is the triage of an issue, kept on it (issues.triage, D270).
type TriageDecision struct {
	State TriageState `json:"state"`
	// Workflow is the workflow the issue runs, once the triage ended.
	Workflow string `json:"workflow,omitempty"`
	// Picked is triage's own pick, whatever a person then chose.
	Picked string `json:"picked,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Candidates are the workflows triage chose among, as they were read when
	// it started.
	Candidates []TriageCandidate `json:"candidates,omitempty"`
	RunID      *uuid.UUID        `json:"run_id,omitempty"`
	// Error is why the triage failed.
	Error     string     `json:"error,omitempty"`
	DecidedBy string     `json:"decided_by,omitempty"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// IsCandidate reports whether name is one of the decision's candidates.
func (d TriageDecision) IsCandidate(name string) bool {
	return slices.ContainsFunc(d.Candidates, func(c TriageCandidate) bool { return c.Name == name })
}

// TriagePick is what the triage role returns: the `triage-pick` output
// contract, described by roles/schemas/triage-pick.json (D270).
type TriagePick struct {
	Workflow string `json:"workflow"`
	Reason   string `json:"reason"`
}

// MaxTriageReason bounds the reason a pick gives.
const MaxTriageReason = 2000

// ParseTriagePick decodes a triage result strictly: unknown fields, trailing
// data and anything outside the contract are rejected. Whether the workflow is
// one of the candidates is for the caller to check.
func ParseTriagePick(raw []byte) (TriagePick, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p TriagePick
	if err := dec.Decode(&p); err != nil {
		return TriagePick{}, fmt.Errorf("triage pick: %w", err)
	}
	if dec.More() {
		return TriagePick{}, errors.New("triage pick: trailing data after the JSON object")
	}
	p.Workflow, p.Reason = strings.TrimSpace(p.Workflow), strings.TrimSpace(p.Reason)
	var errs []error
	if p.Workflow == "" {
		errs = append(errs, errors.New("workflow is required"))
	}
	switch {
	case p.Reason == "":
		errs = append(errs, errors.New("reason is required"))
	case len(p.Reason) > MaxTriageReason:
		errs = append(errs, fmt.Errorf("reason is longer than %d bytes", MaxTriageReason))
	}
	if err := errors.Join(errs...); err != nil {
		return TriagePick{}, fmt.Errorf("triage pick: %w", err)
	}
	return p, nil
}
