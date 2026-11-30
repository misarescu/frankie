//go:build smoke

// Smoke test against a real model through OpenRouter (or, with
// FRANKIE_SMOKE_KEY and FRANKIE_SMOKE_GATEWAY, another OpenAI-compatible
// Responses endpoint). It spends real usage, so it only runs on demand: mise
// run test:smoke-codex.
package codex

import (
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

func TestSmokeRealModel(t *testing.T) {
	runnertest.RunSmoke(t, runnertest.Adapter{
		Binary: "codex",
		New: func(t *testing.T, bin string) runner.Harness {
			return &Harness{Binary: bin, TempDir: t.TempDir(), KillGrace: 2 * time.Second}
		},
	})
}
