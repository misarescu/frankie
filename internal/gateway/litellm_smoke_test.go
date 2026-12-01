//go:build smoke

package gateway

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/store/storetest"
)

// startLiteLLM runs the pinned LiteLLM image against the test Postgres, waits
// until it is ready and returns a client and its base URL. The container is
// removed when the test ends.
func startLiteLLM(t *testing.T) (*Client, string) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not on PATH")
	}
	image := pinnedImage(t)
	// LiteLLM, in a container, reaches the test Postgres and a fake upstream on this host.
	dbURL, err := url.Parse(storetest.DatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(dbURL.Host)
	containerDB := fmt.Sprintf("postgresql://%s@host.docker.internal:%s%s", dbURL.User.String(), port, dbURL.Path)

	cfg := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(cfg, []byte("general_settings:\n  master_key: os.environ/LITELLM_MASTER_KEY\n  database_url: os.environ/DATABASE_URL\n  store_model_in_db: true\n  proxy_batch_write_at: 2\nlitellm_settings:\n  drop_params: true\n  telemetry: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	common := []string{"--platform", "linux/amd64", "--add-host", "host.docker.internal:host-gateway",
		"-e", "DATABASE_URL=" + containerDB, "-e", "LITELLM_MASTER_KEY=sk-smoke", "-e", "CHECKPOINT_DISABLE=1", "-e", "PRISMA_HIDE_UPDATE_MESSAGE=1",
		"-v", cfg + ":/etc/litellm/config.yaml:ro"}
	docker(t, append(append([]string{"run", "--rm"}, common...), image, "--config", "/etc/litellm/config.yaml", "--skip_server_startup")...)
	id := docker(t, append(append([]string{"run", "-d", "-p", "127.0.0.1::4000", "-e", "DISABLE_SCHEMA_UPDATE=true"}, common...), image, "--config", "/etc/litellm/config.yaml", "--port", "4000")...)
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "docker", "rm", "-f", id).Run() })
	hostPort := docker(t, "port", id, "4000/tcp")
	base := "http://127.0.0.1:" + hostPort[strings.LastIndex(hostPort, ":")+1:]

	c, err := New(base, "sk-smoke")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Minute)
	for {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/health/liveliness", nil)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			ok := resp.StatusCode == http.StatusOK
			_ = resp.Body.Close()
			if ok {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("LiteLLM not ready: %v\n%s", err, docker(t, "logs", "--tail", "30", id))
		}
		time.Sleep(3 * time.Second)
	}
	return c, base
}
