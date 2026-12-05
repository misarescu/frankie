package activities

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/config"
)

// SecretOpener opens a sealed secret (secrets.Box).
type SecretOpener interface {
	Decrypt(blob []byte) ([]byte, error)
}

// verifySession is what a Verify session adds to the runner's Start (D248,
// D249): the browser, whether it returns screenshots to the model, and the
// credentials of the run's target as environment variables. The credentials are
// opened here, as the session starts, and travel only over gRPC to the runner:
// never into the pod spec, the workflow's input or history, or a log.
func (a *Activities) verifySession(ctx context.Context, run StartRunResult, api config.API) (*runnerv1.VerifySession, error) {
	vr, err := a.verifyRun(ctx, run)
	if err != nil {
		return nil, err
	}
	env, err := a.verifyCredentials(ctx, vr.ProjectID, vr.Target)
	if err != nil {
		return nil, err
	}
	// Only a model that reads images gets them back from the browser; the
	// others keep the screenshot as a file (D248).
	return &runnerv1.VerifySession{Browser: true, BrowserImages: api == config.APIAnthropic, Env: env}, nil
}

// verifyCredentials opens the target's credentials as name -> value. A run
// whose deployment has no credentials key cannot have any.
func (a *Activities) verifyCredentials(ctx context.Context, projectID uuid.UUID, target string) (map[string]string, error) {
	creds, err := a.Store.ListVerifyCredentials(ctx, projectID, target)
	if err != nil {
		return nil, err
	}
	if len(creds) == 0 {
		return nil, nil
	}
	if a.Secrets == nil {
		return nil, temporal.NewNonRetryableApplicationError("the target has credentials, but this deployment has no credentials key to open them", "config", nil)
	}
	env := make(map[string]string, len(creds))
	for _, c := range creds {
		v, err := a.Secrets.Decrypt(c.SealedSecret)
		if err != nil {
			// The name is safe to show; the value never is.
			return nil, temporal.NewNonRetryableApplicationError(fmt.Sprintf("credential %s cannot be opened (was the credentials key changed?)", c.Name), "config", errors.New("decrypt failed"))
		}
		env[c.Name] = string(v)
	}
	return env, nil
}
