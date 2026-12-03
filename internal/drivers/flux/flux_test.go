package flux

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/gitopstest"
)

const (
	releaseSHA = "1234567890abcdef1234567890abcdef12345678"
	stagePath  = gitopstest.Path
)

func request(versionURL string) drivers.Request {
	cfg := strings.Replace(goodConfig, "http://goodreads-stg.192.168.3.7.nip.io/api/version", versionURL, 1)
	return drivers.Request{
		Stage:      drivers.Stage{Name: "staging", Config: json.RawMessage(cfg)},
		Subject:    drivers.Subject{Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA, ReleaseID: uuid.New()},
		Deployment: drivers.Deployment{ID: uuid.New(), State: drivers.EmptyState},
	}
}

func decode(t *testing.T, s drivers.State) state {
	t.Helper()
	var st state
	if err := json.Unmarshal(s, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// M7, D117: publishing commits the release's tag; rolling back commits the
// previous one back.
func TestPublishAndRollback(t *testing.T) {
	g := gitopstest.New()
	d := drivers.Checked(New(g, nil))
	r := request("http://x/api/version")

	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	st := decode(t, s)
	if st.Commit != "c1" || st.Tag != "sha-1234567" || st.PreviousTag != "sha-a44235f" || g.Tag(t) != "sha-1234567" {
		t.Errorf("state = %+v, pinned %s", st, g.Tag(t))
	}
	msg := g.Head().Message
	for _, want := range []string{"Release 1234567 to staging", "was sha-a44235f", r.Subject.ReleaseID.String(), "Frankie-Deployment: " + r.Deployment.ID.String()} {
		if !strings.Contains(msg, want) {
			t.Errorf("commit message lacks %q:\n%s", want, msg)
		}
	}
	if !strings.Contains(g.Content["c1"], "newTag: sha-1234567 # set by Frankie") {
		t.Errorf("comments lost:\n%s", g.Content["c1"])
	}

	// Publishing again with the state changes nothing.
	r.Deployment.State = s
	if again, err := d.Publish(t.Context(), r); err != nil || decode(t, again) != st || g.Writes != 1 {
		t.Errorf("republish = %s, %v, %d writes", again, err, g.Writes)
	}

	s, err = d.Rollback(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if rb := decode(t, s); rb.RevertCommit != "c2" || g.Tag(t) != "sha-a44235f" || !strings.Contains(g.Head().Message, "Reverts c1") ||
		!strings.Contains(g.Head().Message, "Frankie-Rollback: "+r.Deployment.ID.String()) {
		t.Errorf("rollback state = %+v, pinned %s, message %q", rb, g.Tag(t), g.Head().Message)
	}
	// Rolling back again changes nothing.
	r.Deployment.State = s
	if _, err := d.Rollback(t.Context(), r); err != nil || g.Writes != 2 {
		t.Errorf("second rollback = %v, %d writes", err, g.Writes)
	}
}

// A retry whose earlier attempt committed but lost its state finds the commit.
func TestPublishRetryFindsItsCommit(t *testing.T) {
	g := gitopstest.New()
	d := drivers.Checked(New(g, nil))
	r := request("http://x/api/version")
	if _, err := d.Publish(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	g.Pin(t, "sha-1234567") // an unrelated commit on the file in between keeps the tag
	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	// Two writes: the driver's, and the unrelated one.
	if st := decode(t, s); st.Commit != "c1" || st.PreviousTag != "sha-a44235f" || g.Writes != 2 {
		t.Errorf("state = %+v after %d writes, want the first commit found", st, g.Writes)
	}
}

// A stage that already pins the release's tag is not changed, and not rolled back.
func TestPublishWhenAlreadyPinned(t *testing.T) {
	g := gitopstest.New()
	g.Pin(t, "sha-1234567")
	d := drivers.Checked(New(g, nil))
	r := request("http://x/api/version")
	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if st := decode(t, s); st.Commit != "" || st.Tag != "sha-1234567" || g.Writes != 1 {
		t.Errorf("state = %+v, %d writes", st, g.Writes)
	}
	r.Deployment.State = s
	if _, err := d.Rollback(t.Context(), r); err != nil || g.Writes != 1 || g.Tag(t) != "sha-1234567" {
		t.Errorf("rollback of nothing = %v, %d writes, pinned %s", err, g.Writes, g.Tag(t))
	}
}

// A rollback never undoes a later change.
func TestRollbackWhenMovedOn(t *testing.T) {
	g := gitopstest.New()
	d := drivers.Checked(New(g, nil))
	r := request("http://x/api/version")
	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	g.Pin(t, "sha-7777777")
	r.Deployment.State = s
	if _, err := d.Rollback(t.Context(), r); !errors.Is(err, ErrMovedOn) || g.Tag(t) != "sha-7777777" {
		t.Errorf("rollback = %v, pinned %s; want ErrMovedOn and the later tag kept", err, g.Tag(t))
	}
}

func TestPublishErrors(t *testing.T) {
	g := gitopstest.New()
	d := drivers.Checked(New(g, nil))
	r := request("http://x/api/version")
	r.Stage.Config = json.RawMessage(strings.Replace(string(r.Stage.Config), stagePath, "apps/other/kustomization.yaml", 1))
	if _, err := d.Publish(t.Context(), r); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("missing file = %v, want ErrInvalidConfig", err)
	}
	r = request("http://x/api/version")
	r.Stage.Config = json.RawMessage(strings.Replace(string(r.Stage.Config), "ghcr.io/misarescu/goodreads-clone", "ghcr.io/x/y", 1))
	if _, err := d.Publish(t.Context(), r); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("unknown image = %v, want ErrInvalidConfig", err)
	}
	if err := d.ValidateConfig(t.Context(), json.RawMessage(`{"repo":"x"}`)); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("ValidateConfig = %v", err)
	}
	if err := d.ValidateConfig(t.Context(), json.RawMessage(goodConfig)); err != nil {
		t.Errorf("ValidateConfig(good) = %v", err)
	}
	if c := d.Capabilities(); !c.Rollback || !c.Health || c.Preview || c.Progressive || d.Name() != "flux" {
		t.Errorf("capabilities = %+v", c)
	}
	if _, err := New(g, nil).Promote(t.Context(), r, drivers.RolloutStep{Name: "x"}); !errors.Is(err, drivers.ErrUnsupported) {
		t.Errorf("Promote = %v, want ErrUnsupported", err)
	}
}

// The stage runs a release once its version URL reports the commit.
func TestStatus(t *testing.T) {
	answer := `{"version":"1234567"}`
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	d := drivers.Checked(New(gitopstest.New(), srv.Client()))
	r := request(srv.URL + "/api/version")

	tests := []struct {
		answer string
		code   int
		phase  drivers.Phase
		msg    string
	}{
		{`{"version":"1234567"}`, 200, drivers.PhaseReady, "version is 1234567"},
		{`{"version":"` + releaseSHA + `"}`, 200, drivers.PhaseReady, "version is " + releaseSHA},
		{`{"version":"a44235f"}`, 200, drivers.PhaseProgressing, "version is a44235f"},
		{`{"version":"123"}`, 200, drivers.PhaseProgressing, "version is 123"},
		{`{"version":"` + strings.Repeat("x", 100) + `"}`, 200, drivers.PhaseProgressing, "version is " + strings.Repeat("x", 64) + "..."},
		{`{"other":"1234567"}`, 200, drivers.PhaseProgressing, "reports no version"},
		{`<html>secret</html>`, 200, drivers.PhaseProgressing, "did not answer JSON"},
		{`{"version":"1234567"}`, 503, drivers.PhaseProgressing, "answered 503"},
	}
	for _, tt := range tests {
		answer, code = tt.answer, tt.code
		st, err := d.Status(t.Context(), r)
		if err != nil || st.Phase != tt.phase || !strings.HasSuffix(st.Message, tt.msg) {
			t.Errorf("%s (%d): status = %+v, %v; want %s %q", tt.answer, tt.code, st, err, tt.phase, tt.msg)
		}
	}
	srv.Close()
	if _, err := d.Status(t.Context(), r); err == nil {
		t.Error("an unreachable version URL is no error")
	}
}

// M15, D180: the driver deploys the commit of the subject's repository, whose
// image the stage pins, and reports the release's other repositories as not
// deployed by the stage.
func TestReleaseOfSeveralRepositories(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"1234567"}`))
	}))
	defer srv.Close()
	repo := gitopstest.New()
	d := drivers.Checked(New(repo, srv.Client()))
	r := request(srv.URL + "/api/version")
	r.Subject.Commits = []drivers.Commit{{Repo: r.Subject.Repo, SHA: releaseSHA}, {Repo: "misarescu/GoodreadsCloneMobile", SHA: "feedface00000000000000000000000000000000"}}

	if _, err := d.Publish(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if got := repo.Tag(t); !strings.Contains(got, releaseSHA[:7]) {
		t.Errorf("stage pins %q, want the primary's commit %s", got, releaseSHA[:7])
	}
	st, err := d.Status(t.Context(), r)
	if err != nil || st.Phase != drivers.PhaseReady {
		t.Fatalf("Status = %+v, %v; want ready", st, err)
	}
	if want := []string{"misarescu/GoodreadsCloneMobile"}; !slices.Equal(st.NotDeployed, want) {
		t.Errorf("not deployed = %v, want %v", st.NotDeployed, want)
	}

	// A release of one repository reports nothing.
	one := request(srv.URL + "/api/version")
	if st, err := d.Status(t.Context(), one); err != nil || len(st.NotDeployed) != 0 {
		t.Errorf("single-repo Status = %+v, %v; want nothing not deployed", st, err)
	}
}
