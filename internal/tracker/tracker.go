// Package tracker defines the provider-neutral issue tracker a project takes
// its issues from (M19, D213, D230): its primary repository's git host
// (GitHub, GitLab, Bitbucket) by default, or a tracker connection (Jira Cloud,
// Linear) with a scope. Intake, write-back, issue writing and the webhook
// receiver reach every tracker through these types.
package tracker

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// Kind names a tracker implementation.
type Kind string

const (
	KindGitHub    Kind = "github"
	KindGitLab    Kind = "gitlab"
	KindBitbucket Kind = "bitbucket"
	KindJira      Kind = "jira"
	KindLinear    Kind = "linear"
)

// Query selects the open issues a project takes in (D213 (5)). Filter, when
// set, replaces Label: a JQL clause on Jira, a Linear IssueFilter as JSON.
type Query struct {
	Label  string
	Filter string
}

// Capabilities says what a tracker can keep, checked at save time (D150).
type Capabilities struct {
	// SubIssues: Children returns children and CreateIssue writes a parent.
	SubIssues bool
	// Blockers: BlockedBy returns blockers and CreateIssue writes them.
	Blockers bool
	// BodyUpdate: UpdateIssueBody is supported (D153).
	BodyUpdate bool
	// OwnKeys: Frankie keys take the tracker's numbers, so an issue Frankie
	// writes is created on the tracker before it has a key (D231).
	OwnKeys bool
	// Filter: Query.Filter is supported.
	Filter bool
}

// Tracker is one project's issue tracker, bound to its scope: a repository, a
// Jira project or a Linear team. Single issues are addressed by Ref
// (domain.ExternalIssue.Ref), never by a repository and number (D230).
type Tracker interface {
	Kind() Kind
	Capabilities() Capabilities
	// Scope is the repository, Jira project key or Linear team key the tracker
	// is bound to; an issue of another scope has a different Scope.
	Scope() string
	// List returns the scope's open issues matching q.
	List(ctx context.Context, q Query) ([]domain.ExternalIssue, error)
	// Children returns parent's children, open or closed. It is called only
	// when parent.SubIssues > 0.
	Children(ctx context.Context, parent domain.ExternalIssue) ([]domain.ExternalIssue, error)
	// BlockedBy returns the issues issue waits for, open or closed. It is
	// called only when issue.OpenBlockers > 0.
	BlockedBy(ctx context.Context, issue domain.ExternalIssue) ([]domain.ExternalIssue, error)
	// Get reads one issue; a deleted or unreadable one is
	// domain.ErrExternalIssueGone.
	Get(ctx context.Context, ref string) (domain.ExternalIssue, error)
	// UpdateStatus writes an issue's Frankie status back (D213 (4)): running
	// starts it, merged or released completes it, canceled cancels it; other
	// statuses change nothing. Git hosts close on completion and cancel only.
	UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error
	Comment(ctx context.Context, ref, body string) error
	// CreateIssue opens an issue in the scope. A relation the tracker cannot
	// keep is domain.ErrIssueRelationUnsupported, and an issue created whose
	// relations then failed is a *domain.PartialIssueError (D174).
	CreateIssue(ctx context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error)
	// UpdateIssueBody replaces an issue's text when unchanged since
	// ifUpdatedAt, else returns a *domain.IssueChangedError (D153); a tracker
	// without Capabilities.BodyUpdate returns domain.ErrBodyUpdateUnsupported.
	UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error)
}

// IsGitHost reports whether k is a git host's issue tracker: its issues are
// closed by a change request's "Closes #n" and live in the project's own
// repository host (D213 (1)), unlike a tracker connection's (D233).
func IsGitHost(k Kind) bool {
	switch k {
	case KindGitHub, KindGitLab, KindBitbucket:
		return true
	}
	return false
}

// StatusNamer is a Tracker that writes the status names a project's config
// gives it (D233 (3)) in place of the ones its status categories pick. The
// resolver applies them when the tracker implements it.
type StatusNamer interface {
	// WithStatusNames returns the tracker writing names[domain.IssueRunning]
	// when an issue starts, names[domain.IssueMerged] when it completes (merged
	// and released) and names[domain.IssueCanceled] when it is canceled; a
	// status without a name keeps the tracker's own choice.
	WithStatusNames(names map[domain.IssueStatus]string) Tracker
}

// Resolver finds a project's tracker: its tracker connection and scope, or
// its primary repository's git host when it names none (D213 (1)).
type Resolver interface {
	ForProject(ctx context.Context, projectID uuid.UUID) (Tracker, error)
}

// Connection is a tracker connection as a connector needs it to build a
// Tracker, with its secrets decrypted (D148).
type Connection struct {
	ID   uuid.UUID
	Kind Kind
	// BaseURL is the Jira site (https://<site>.atlassian.net); empty for Linear.
	BaseURL string
	// Auth is "token" or "oauth".
	Auth string
	// Username is the Jira account email for token auth.
	Username string
	// Token is the API token or key (token auth) or the OAuth access token.
	Token string
	// CloudID is the Atlassian site id OAuth calls go through
	// (https://api.atlassian.com/ex/jira/<cloud id>); empty otherwise.
	CloudID string
}

// Delivery is a verified webhook delivery from a tracker. As for git hosts
// (D152), it is only a hint that issues changed: intake re-reads them.
type Delivery struct {
	// ID identifies the delivery for replay protection.
	ID string
	// Scopes are the scopes whose issues changed (a Jira project key, a Linear
	// team key); none means nothing Frankie reads changed.
	Scopes []string
}

// Decoder verifies a delivery with the connection's webhook secret and reads
// its scopes. A bad signature is connectors.ErrBadSignature, an unreadable
// body connectors.ErrMalformedWebhook.
type Decoder func(secret []byte, header http.Header, body []byte) (Delivery, error)

// Registrar makes a scope's webhook exist and point at url, signed with
// secret where the tracker signs with a shared secret. It returns when the
// webhook expires (Jira OAuth webhooks, 30 days) or the zero time.
type Registrar interface {
	EnsureWebhook(ctx context.Context, scope, url, secret string) (expires time.Time, err error)
}

// OAuth describes a tracker kind's OAuth 2.0 authorization code flow
// (D213 (2), D232).
type OAuth struct {
	AuthorizeURL string
	TokenURL     string
	Scopes       []string
	// ScopeSeparator joins Scopes: "," on Linear, " " on Atlassian.
	ScopeSeparator string
	// Params are extra authorize parameters (Linear actor=app; Atlassian
	// audience=api.atlassian.com and prompt=consent).
	Params url.Values
	// TokenJSON sends token requests as JSON (Atlassian) instead of a form.
	TokenJSON bool
}

// Token is an OAuth token pair.
type Token struct {
	Access  string
	Refresh string
	// Expiry is zero when the token does not expire.
	Expiry time.Time
}

// Scope is a place a tracker connection can take issues from: a Jira project
// or a Linear team, by key, offered when a project picks its tracker.
type Scope struct {
	Key  string
	Name string
}

// Connector builds and inspects one kind's trackers (connectors/jira,
// connectors/linear). The control plane keeps one per kind.
type Connector interface {
	Kind() Kind
	// Tracker builds the tracker of one scope on conn.
	Tracker(conn Connection, scope string) (Tracker, error)
	// Test checks conn's credentials and says who they act as.
	Test(ctx context.Context, conn Connection) (string, error)
	// Scopes lists the scopes conn can read.
	Scopes(ctx context.Context, conn Connection) ([]Scope, error)
	// OAuth is the kind's authorization code flow.
	OAuth() OAuth
	// Authorized fills what an OAuth connection learns once it holds an access
	// token: Jira's BaseURL and CloudID from the token's accessible site.
	Authorized(ctx context.Context, conn Connection) (Connection, error)
	// Decoder verifies the kind's webhook deliveries.
	Decoder() Decoder
	// Registrar registers webhooks with conn's credentials.
	Registrar(conn Connection) Registrar
}
