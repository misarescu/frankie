package trackerconn

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// builtTracker is the tracker a connector built, with what it was built from.
type builtTracker struct {
	trackertest.Base
	conn  tracker.Connection
	scope string
	names map[domain.IssueStatus]string
}

func (b *builtTracker) Kind() tracker.Kind { return tracker.KindJira }

// WithStatusNames returns the same tracker naming statuses.
func (b *builtTracker) WithStatusNames(names map[domain.IssueStatus]string) tracker.Tracker {
	c := *b
	c.names = names
	return &c
}

// buildingConnector builds a builtTracker for the connection and scope it gets.
type buildingConnector struct{ *fakeConnector }

func (c buildingConnector) Tracker(conn tracker.Connection, scope string) (tracker.Tracker, error) {
	return &builtTracker{Base: trackertest.Base{ScopeName: scope}, conn: conn, scope: scope}, nil
}

// plainConnector builds a tracker that takes no status names.
type plainConnector struct{ *fakeConnector }

func (c plainConnector) Tracker(_ tracker.Connection, scope string) (tracker.Tracker, error) {
	return trackertest.Base{ScopeName: scope}, nil
}

func TestResolverForProject(t *testing.T) { // M19, D213 (1), D232, D233 (3)
	r := newRig(t, tracker.KindJira, true, func(url.Values, http.ResponseWriter) {})
	r.svc.Connectors[tracker.KindJira] = buildingConnector{r.conn}
	ctx := t.Context()
	res := &Resolver{Service: r.svc}
	p, err := r.st.CreateProject(ctx, "p1", "pone")
	if err != nil {
		t.Fatal(err)
	}

	// A project that names no tracker is left to its git host.
	if got, ok, err := res.ForProject(ctx, p.ID); err != nil || ok || got != nil {
		t.Fatalf("no tracker: %v, %v, %v; want none", got, ok, err)
	}

	sealed, _, _ := r.svc.Seal("jira-token-1234")
	rec, err := r.st.CreateTrackerConnection(ctx, store.NewTrackerConnection{Name: "fs", Kind: "jira", AuthType: "token", Username: "bot@fs.example",
		BaseURL: "https://fs.atlassian.net", SealedCredential: sealed})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.SetProjectTracker(ctx, p.ID, store.ProjectTracker{ConnectionID: &rec.ID, Scope: "FL"}, "ana"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := res.ForProject(ctx, p.ID)
	if err != nil || !ok {
		t.Fatalf("ForProject = %v, %v, %v", got, ok, err)
	}
	bt := got.(*builtTracker)
	if bt.scope != "FL" || bt.conn.Token != "jira-token-1234" || bt.conn.Username != "bot@fs.example" || bt.names != nil {
		t.Errorf("built %+v; want scope FL, the decrypted token and no names", bt)
	}

	// The config's status names reach a tracker that takes them.
	if err := r.st.SetProjectTrackerStatuses(ctx, p.ID, map[string]string{"start": "In Review", "cancel": "Won't do"}); err != nil {
		t.Fatal(err)
	}
	got, _, err = res.ForProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if names := got.(*builtTracker).names; len(names) != 2 || names[domain.IssueRunning] != "In Review" || names[domain.IssueCanceled] != "Won't do" {
		t.Errorf("names = %v, want start and cancel", names)
	}

	// A tracker that takes no names is returned as it is.
	r.svc.Connectors[tracker.KindJira] = plainConnector{r.conn}
	if got, _, err = res.ForProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	} else if _, ok := got.(*builtTracker); ok {
		t.Errorf("got %T, want the plain tracker", got)
	}

	// A kind without a connector is an error, not the git host.
	delete(r.svc.Connectors, tracker.KindJira)
	if _, ok, err := res.ForProject(ctx, p.ID); !errors.Is(err, ErrNoConnector) || ok {
		t.Errorf("no connector: ok %v err %v, want ErrNoConnector", ok, err)
	}
	if _, _, err := res.ForProject(ctx, uuid.New()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown project err = %v, want ErrNotFound", err)
	}
}

func TestResolverRefreshesAndReportsReauthorization(t *testing.T) { // M19, D232
	revoked := false
	r := newRig(t, tracker.KindJira, true, func(_ url.Values, w http.ResponseWriter) {
		if revoked {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusForbidden)
			return
		}
		writeToken(w, "access-2", "refresh-2", 3600)
	})
	r.svc.Connectors[tracker.KindJira] = buildingConnector{r.conn}
	ctx := t.Context()
	r.registerApp(t, "jira")
	conn := r.oauthConnection(t, "jira")
	res := &Resolver{Service: r.svc}
	p, _ := r.st.CreateProject(ctx, "p1", "pone")
	if _, err := r.st.SetProjectTracker(ctx, p.ID, store.ProjectTracker{ConnectionID: &conn.ID, Scope: "FL"}, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := res.ForProject(ctx, p.ID); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("unauthorized err = %v, want ErrNotAuthorized", err)
	}
	seal := func(s string) []byte { b, _ := r.svc.Box.Encrypt([]byte(s)); return b }
	expiring := r.now.Add(time.Minute)
	if _, err := r.st.SetTrackerTokens(ctx, store.TrackerTokens{ID: conn.ID, SealedAccess: seal("access-1"), SealedRefreshToken: seal("refresh-1"), ExpiresAt: &expiring,
		CloudID: "cloud-9", BaseURL: "https://fs.atlassian.net"}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := res.ForProject(ctx, p.ID)
	if err != nil || !ok {
		t.Fatalf("ForProject = %v, %v, %v", got, ok, err)
	}
	if tok := got.(*builtTracker).conn.Token; tok != "access-2" {
		t.Errorf("token = %q, want the refreshed access-2", tok)
	}

	revoked = true
	*r.now = r.now.Add(2 * time.Hour)
	if _, _, err := res.ForProject(ctx, p.ID); !errors.Is(err, ErrNeedsReauth) {
		t.Fatalf("revoked err = %v, want ErrNeedsReauth", err)
	}
	if _, _, err := res.ForProject(ctx, p.ID); !errors.Is(err, ErrNeedsReauth) {
		t.Errorf("flagged connection err = %v, want ErrNeedsReauth", err)
	}
}
