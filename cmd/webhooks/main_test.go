package main

import "testing"

// The binary only wires configuration; behavior is tested in internal/webhooks.
func TestRunRequiresItsConfiguration(t *testing.T) {
	t.Setenv("FRANKIE_DATABASE_URL", "")
	t.Setenv("FRANKIE_CREDENTIALS_KEY", "")
	if err := run(nil); err == nil {
		t.Error("run without FRANKIE_DATABASE_URL succeeded")
	}
	t.Setenv("FRANKIE_DATABASE_URL", "postgres://localhost:1/none")
	if err := run(nil); err == nil {
		t.Error("run without FRANKIE_CREDENTIALS_KEY succeeded")
	}
}
