// Command webhooks is the internet-facing receiver for provider webhook
// deliveries (D152, D155). It checks each delivery's signature and records a
// hint in Postgres; the control plane, which stays cluster-internal, reads
// the hints. It never runs migrations: the control plane owns the schema.
//
//	FRANKIE_DATABASE_URL     Postgres URL (required)
//	FRANKIE_CREDENTIALS_KEY  AES-256-GCM key that decrypts the connections' webhook secrets, >= 32 bytes (required)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/connectors/gitlab"
	"github.com/misarescu/frankie/internal/connectors/jira"
	"github.com/misarescu/frankie/internal/connectors/linear"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/webhooks"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "webhooks:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("webhooks", flag.ContinueOnError)
	addr := fs.String("listen", ":8082", "listen address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	dbURL := os.Getenv("FRANKIE_DATABASE_URL")
	if dbURL == "" {
		return errors.New("FRANKIE_DATABASE_URL is required")
	}
	box, err := secrets.NewBox([]byte(os.Getenv("FRANKIE_CREDENTIALS_KEY")))
	if err != nil {
		return fmt.Errorf("FRANKIE_CREDENTIALS_KEY: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	st, err := openStore(ctx, dbURL, log)
	if err != nil {
		return err
	}
	defer st.Close()

	rec := &webhooks.Receiver{
		Store: st, Secrets: box, Log: log,
		Decoders: map[domain.GitProviderKind]connectors.WebhookDecoder{
			domain.GitProviderGitHub: github.DecodeWebhook,
			domain.GitProviderGitLab: gitlab.DecodeWebhook,
		},
		TrackerDecoders: trackerDecoders(),
	}
	go rec.Prune(ctx)

	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", *addr, err)
	}
	srv := &http.Server{Handler: rec.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	errs := make(chan error, 1)
	go func() {
		if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()
	log.Info("serving", "addr", lis.Addr().String())
	select {
	case <-ctx.Done():
	case err := <-errs:
		return fmt.Errorf("serve: %w", err)
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// trackerDecoders are the issue trackers' webhook decoders (M19, D238, D241),
// the same connectors the control plane registers. A kind with no decoder has
// no endpoint.
func trackerDecoders() map[tracker.Kind]tracker.Decoder {
	return map[tracker.Kind]tracker.Decoder{
		tracker.KindJira:   jira.New(jira.Options{}).Decoder(),
		tracker.KindLinear: linear.Connector{}.Decoder(),
	}
}

// openStore retries until Postgres accepts connections: in a cluster the
// receiver may start before the database is ready.
func openStore(ctx context.Context, url string, log *slog.Logger) (*store.Store, error) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		st, err := store.Open(ctx, url)
		if err == nil {
			return st, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("database not reachable: %w", err)
		}
		log.Info("waiting for database", "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
