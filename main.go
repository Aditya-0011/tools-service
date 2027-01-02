package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"runtime"
	"runtime/debug"
	"time"

	"tools/controller"
	"tools/db"
	"tools/internal/publish"

	"buf.build/go/protovalidate"
	grpcx "github.com/Aditya-0011/infra-common/grpcx/go"
)

const (
	defaultPort     = "7298"
	defaultMetrics  = "127.0.0.1:9298"
	startupTimeout  = 10 * time.Second
	shutdownTimeout = 10 * time.Second
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	if err := run(); err != nil {
		slog.Error("tools service failed", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	slog.Info("runtime config",
		slog.Int("GOMAXPROCS", runtime.GOMAXPROCS(0)),
		slog.Int64("GOMEMLIMIT_MiB", debug.SetMemoryLimit(-1)/1024/1024),
	)

	serverConfig, err := grpcx.ServerConfigFromEnv(defaultPort, defaultMetrics)
	if err != nil {
		return err
	}

	publishConfig, err := publish.ConfigFromEnv()
	if err != nil {
		return err
	}
	if missing := publishConfig.Missing(); len(missing) > 0 {
		slog.Warn("folio publishing disabled: these variables are missing or invalid (FOLIO_PUBLIC_URL must be an absolute http(s) URL)", slog.Any("variables", missing))
	} else if !publishConfig.Revalidates() {
		slog.Warn("folio revalidation disabled: FOLIO_REVALIDATE_URL or FOLIO_REVALIDATE_SECRET is not set")
	}
	pub := publish.New(publishConfig)
	defer pub.Wait()

	postgresURL := os.Getenv("POSTGRES_URL")
	if postgresURL == "" {
		return errors.New("POSTGRES_URL is not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), startupTimeout)
	defer cancel()

	pool, err := db.Connect(ctx, postgresURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	slog.Info("connected to postgres")

	validator, err := protovalidate.New()
	if err != nil {
		return err
	}

	srv, err := grpcx.NewServer(serverConfig, validator)
	if err != nil {
		return err
	}
	controller.Register(srv, pool, pub)

	return srv.Run(shutdownTimeout)
}
