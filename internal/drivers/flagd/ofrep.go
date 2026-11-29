package flagd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/misarescu/frankie/internal/drivers"
)

// statusKey is the targeting key Status evaluates flags for. The revision
// metadata does not depend on who asks.
const statusKey = "frankie-status"

// errFlagNotFound is the OFREP error code for a flag flagd does not serve.
const errFlagNotFound = "FLAG_NOT_FOUND"

// revisionRE is what a revision looks like when flagd reports one: only such
// text is quoted back in a message.
var revisionRE = regexp.MustCompile(`^[A-Za-z0-9/_.-]{1,80}$`)

// Status implements drivers.Driver: ready once flagd's OFREP endpoint serves
// every flag the deployment changed at the revision the deployment set, or,
// for a flag a rollback removed, no longer serves it. A flag flagd serves at
// another revision, or does not serve yet, is progressing.
func (d *Driver) Status(ctx context.Context, r drivers.Request) (drivers.Status, error) {
	cfg, st, err := d.load(r)
	if err != nil {
		return drivers.Status{}, err
	}
	waiting := 0
	for _, key := range slices.Sorted(maps.Keys(st.Flags)) {
		rec := st.Flags[key]
		if rec.Revision == "" && !rec.Absent {
			continue
		}
		waiting++
		got, why, err := d.served(ctx, cfg, key)
		if err != nil {
			return drivers.Status{}, err
		}
		switch {
		case why != "":
			return drivers.Status{Phase: drivers.PhaseProgressing, Message: "flag " + key + ": " + why}, nil
		case rec.Absent && got != "":
			return drivers.Status{Phase: drivers.PhaseProgressing, Message: "flag " + key + " is still served"}, nil
		case !rec.Absent && got != rec.Revision:
			return drivers.Status{Phase: drivers.PhaseProgressing, Message: "flag " + key + " is served at " + quoted(got)}, nil
		}
	}
	return drivers.Status{Phase: drivers.PhaseReady, Message: fmt.Sprintf("flagd serves %d flag(s) as set", waiting)}, nil
}

// served asks flagd for key, as OFREP says: the revision it serves, empty when
// it serves no such flag, or why it cannot tell. The error is a bad URL or an
// unreachable flagd.
func (d *Driver) served(ctx context.Context, cfg Config, key string) (rev, why string, err error) {
	url := strings.TrimRight(cfg.EvaluateURL, "/") + "/evaluate/flags/" + key
	body, _ := json.Marshal(map[string]any{"context": map[string]any{"targetingKey": statusKey}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := d.http.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("flagd: %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		ErrorCode string `json:"errorCode"`
		Metadata  struct {
			Revision string `json:"frankieRevision"`
		} `json:"metadata"`
	}
	decoded := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out) == nil
	switch {
	case decoded && out.ErrorCode == errFlagNotFound:
		return "", "", nil
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Sprintf("flagd answered %d", resp.StatusCode), nil
	case !decoded:
		return "", "flagd did not answer JSON", nil
	case out.ErrorCode != "":
		return "", "flagd answered an error", nil
	case out.Metadata.Revision == "":
		return "", "flagd reports no revision", nil
	}
	return out.Metadata.Revision, "", nil
}

// quoted is a revision flagd reported, safe to put in a message.
func quoted(rev string) string {
	if rev == "" {
		return "no revision"
	}
	if !revisionRE.MatchString(rev) {
		return "another revision"
	}
	return rev
}
