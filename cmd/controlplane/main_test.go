package main

import (
	"testing"

	"github.com/misarescu/frankie/internal/controlplane"
)

// The binary only wires configuration; behavior is tested in internal/controlplane.
func TestRunRequiresDatabaseURL(t *testing.T) {
	t.Setenv("FRANKIE_DATABASE_URL", "")
	if err := run(); err == nil {
		t.Error("run without FRANKIE_DATABASE_URL succeeded")
	}
}

// A light preview's control plane runs in a pod without a service account
// token, so it must not build a cluster client (M20.1, D266).
func TestKubeClientLightPreview(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.32.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	tests := []struct {
		name    string
		preview bool
		wantErr bool
	}{
		{"light preview skips the client", true, false},
		{"factory needs the token", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := controlplane.Config{Auth: controlplane.AuthConfig{PreviewUser: tt.preview}}
			kube, err := kubeClient(&cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("kubeClient error = %v, want error %v", err, tt.wantErr)
			}
			if kube != nil {
				t.Error("kubeClient built a client without a service account token")
			}
		})
	}
}
