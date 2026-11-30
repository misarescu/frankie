//go:build smoke

// Smoke test against a real Gemini model, called directly with a Gemini API
// key in place of the LLM gateway. It spends real usage, so it only runs on
// demand: mise run test:smoke-antigravity (needs GEMINI_API_KEY; without it the
// test skips).
package antigravity

import (
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

func TestSmokeRealModel(t *testing.T) {
	runnertest.RunSmoke(t, runnertest.Adapter{
		Binary: "agy",
		New: func(t *testing.T, bin string) runner.Harness {
			return &Harness{Binary: bin, KillGrace: 2 * time.Second}
		},
		Smoke: &runnertest.SmokeTarget{
			KeyEnv:  "GEMINI_API_KEY",
			Gateway: "https://generativelanguage.googleapis.com",
			API:     runner.ModelAPIGemini,
			Model:   "gemini-3.8-flash",
		},
	})
}
