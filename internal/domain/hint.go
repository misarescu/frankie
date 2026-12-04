package domain

// HintKind says what a provider reported as changed (D152).
type HintKind string

const (
	// HintIssue: an issue of the repository changed.
	HintIssue HintKind = "issue"
	// HintChangeRequest: a change request of the repository changed.
	HintChangeRequest HintKind = "change_request"
	// HintCI: a CI result for a commit of the repository changed.
	HintCI HintKind = "ci"
)

// Valid reports whether k is a known kind.
func (k HintKind) Valid() bool {
	return k == HintIssue || k == HintChangeRequest || k == HintCI
}

// ProviderHint says that a repository, or one object of it, changed on its
// provider. It is not the new state: Frankie fetches the state through the
// paths it already polls, and the poll stays the reconciler (D152, D155).
type ProviderHint struct {
	ID int64 `json:"id"`
	// Repo is the repository's full name, as the provider spells it.
	Repo string   `json:"repo"`
	Kind HintKind `json:"kind"`
	// Number is the issue or change request number; zero when the hint names
	// the repository, or a commit, only.
	Number int `json:"number,omitempty"`
	// SHA is the commit a CI hint or change request hint is about; empty if unknown.
	SHA string `json:"sha,omitempty"`
	// TrackerConnection is the tracker connection's ID when an issue tracker
	// (Jira, Linear) reported the change instead of a git host, and Scope the
	// Jira project or Linear team it is in; Repo is then empty (D238).
	TrackerConnection string `json:"tracker_connection,omitempty"`
	Scope             string `json:"scope,omitempty"`
}
