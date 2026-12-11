// Command ingest streams ENTSO-E market documents from a Pub/Sub pull
// subscription into BigQuery. It serves only /healthz and /readyz over HTTP;
// /readyz reports ready once the subscriber is receiving.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	"cloud.google.com/go/pubsub/v2"

	"github.com/pytsekas/experiment-go/internal/config"
	"github.com/pytsekas/experiment-go/internal/consumption"
	"github.com/pytsekas/experiment-go/internal/consumption/bqsink"
	"github.com/pytsekas/experiment-go/internal/consumption/pull"
	"github.com/pytsekas/experiment-go/internal/consumption/quarantine"
	"github.com/pytsekas/experiment-go/internal/consumption/xmlfmt"
	"github.com/pytsekas/experiment-go/internal/httpapi"
	"github.com/pytsekas/experiment-go/internal/logger"
)

// version is injected at build time: -ldflags "-X main.version=$(git describe)".
var version = "dev"

var errNotReady = errors.New("subscriber not receiving yet")

// readiness is the httpapi.Pinger of the ingest binary: it fails until the
// subscriber has started receiving.
type readiness struct{ ready atomic.Bool }

var _ httpapi.Pinger = (*readiness)(nil)

func (r *readiness) Ping(context.Context) error {
	if !r.ready.Load() {
		return errNotReady
	}

	return nil
}

func (r *readiness) markReady() { r.ready.Store(true) }

func main() {
	if err := run(); err != nil {
		// The logger may not exist yet, so fail loudly on stderr too.
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// Config comes first so a missing setting fails before any GCP client exists.
	cfg, err := config.Load(config.RoleIngest)
	if err != nil {
		return err
	}

	log := logger.New(os.Stdout, cfg.Logger.Level, cfg.Logger.Format).With(
		slog.String("service", "experiment-go-ingest"),
		slog.String("version", version),
		slog.String("env", cfg.Env),
	)
	slog.SetDefault(log)

	// ctx is cancelled on SIGINT/SIGTERM, which starts graceful shutdown.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	handler, closeAll, err := build(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeAll()

	client, err := pubsub.NewClient(ctx, pubsub.DetectProjectID)
	if err != nil {
		return fmt.Errorf("pubsub client: %w", err)
	}
	defer func() {
		if cerr := client.Close(); cerr != nil {
			log.Error("closing pubsub client", slog.String("error", cerr.Error()))
		}
	}()

	sub := client.Subscriber(cfg.Ingest.Subscription)
	sub.ReceiveSettings.MaxOutstandingMessages = cfg.Ingest.MaxOutstanding

	ready := &readiness{}
	srv := httpapi.NewServer(cfg.HTTP, httpapi.NewRouter(httpapi.Deps{
		Logger:   log,
		Version:  version,
		Prodlike: cfg.IsProduction(),
		DB:       ready,
	}), log)

	log.Info("ingest starting",
		slog.String("subscription", cfg.Ingest.Subscription),
		slog.Int("max_outstanding", cfg.Ingest.MaxOutstanding),
		slog.String("dataset", cfg.Ingest.BQDataset),
		slog.String("table", cfg.Ingest.BQTable))

	return runBoth(ctx,
		func(c context.Context) error { return srv.Run(c) },
		func(c context.Context) error { return pull.Run(c, sub, handler, ready.markReady) })
}

// build wires the sink, quarantine and parsers into a pull handler and returns
// a function releasing the clients it opened.
func build(ctx context.Context, cfg config.Config, log *slog.Logger) (*pull.Handler, func(), error) {
	sink, err := bqsink.New(ctx, bqsink.Config{
		Project: cfg.Ingest.BQProject,
		Dataset: cfg.Ingest.BQDataset,
		Table:   cfg.Ingest.BQTable,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("ingest: %w", err)
	}

	parked, err := quarantine.NewGCS(ctx, cfg.Ingest.QuarantineBucket)
	if err != nil {
		_ = sink.Close()

		return nil, nil, fmt.Errorf("ingest: %w", err)
	}

	registry := consumption.NewRegistry()
	xmlfmt.NewESMP(cfg.Ingest.BatchRows).Register(registry)
	xmlfmt.NewEnergyAccount(cfg.Ingest.BatchRows).Register(registry)

	handler := pull.NewHandler(consumption.NewService(registry, sink, log), parked, log)

	return handler, func() {
		if err := sink.Close(); err != nil {
			log.Error("closing sink", slog.String("error", err.Error()))
		}
		if err := parked.Close(); err != nil {
			log.Error("closing quarantine", slog.String("error", err.Error()))
		}
	}, nil
}

// runBoth runs both functions concurrently. When either returns, the other is
// cancelled; the first error that is not a cancellation is returned.
func runBoth(ctx context.Context, a, b func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	errs := make(chan error, 2)
	for _, fn := range []func(context.Context) error{a, b} {
		go func() {
			err := fn(ctx)
			cancel()
			errs <- err
		}()
	}

	var first error
	for range 2 {
		if err := <-errs; err != nil && !errors.Is(err, context.Canceled) && first == nil {
			first = err
		}
	}

	return first
}
