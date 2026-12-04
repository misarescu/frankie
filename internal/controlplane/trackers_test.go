package controlplane

import (
	"bytes"
	"testing"

	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/trackerconn"
)

func TestTrackerConnectorsHasBothKinds(t *testing.T) { // M19, D241
	got := trackerConnectors()
	for _, kind := range []tracker.Kind{tracker.KindJira, tracker.KindLinear} {
		c, ok := got[kind]
		if !ok || c == nil {
			t.Errorf("no connector registered for %s", kind)
			continue
		}
		if c.Kind() != kind {
			t.Errorf("the connector registered for %s is %s's", kind, c.Kind())
		}
		if c.Decoder() == nil {
			t.Errorf("the %s connector has no webhook decoder", kind)
		}
	}
	if len(got) != 2 {
		t.Errorf("registered kinds = %d, want jira and linear only", len(got))
	}
}

// A project that names a tracker connection gets the tracker of its kind from
// the control plane's own registry and resolver (D213 (1), D241).
func TestTrackerResolverBuildsEachKindFromTheRegistry(t *testing.T) { // M19, D241
	st := storetest.New(t)
	box, err := secrets.NewBox(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Encrypt([]byte("api-token"))
	if err != nil {
		t.Fatal(err)
	}
	conns := &trackerconn.Service{Store: st, Box: box, Connectors: trackerConnectors()}
	resolver := newTrackerResolver(st, (*router.Router)(nil), conns)

	tests := []struct {
		kind  tracker.Kind
		in    store.NewTrackerConnection
		scope string
	}{
		{tracker.KindLinear, store.NewTrackerConnection{Name: "linear", Kind: "linear", AuthType: "token", SealedCredential: sealed}, "FL"},
		{tracker.KindJira, store.NewTrackerConnection{Name: "jira", Kind: "jira", AuthType: "token", BaseURL: "https://fs.atlassian.net", Username: "bot@example.com", SealedCredential: sealed}, "FS"},
	}
	for i, tc := range tests {
		t.Run(string(tc.kind), func(t *testing.T) {
			c, err := st.CreateTrackerConnection(t.Context(), tc.in)
			if err != nil {
				t.Fatal(err)
			}
			p, err := st.CreateProject(t.Context(), string(tc.kind), "t"+string(rune('a'+i)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.SetProjectTracker(t.Context(), p.ID, store.ProjectTracker{ConnectionID: &c.ID, Scope: tc.scope}, "test"); err != nil {
				t.Fatal(err)
			}
			if err := st.SetProjectTrackerStatuses(t.Context(), p.ID, map[string]string{"start": "In Review", "complete": "Shipped"}); err != nil {
				t.Fatal(err)
			}
			got, err := resolver.ForProject(t.Context(), p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind() != tc.kind || got.Scope() != tc.scope {
				t.Errorf("tracker = %s %s, want %s %s", got.Kind(), got.Scope(), tc.kind, tc.scope)
			}
		})
	}
}
