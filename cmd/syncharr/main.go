// Command syncharr syncs subtitles with their video, as Bazarr asks after
// downloading them, one at a time, with ffsubsync. It tells on Telegram how
// each sync went, or once a day how they all did, and serves the web page
// where the syncs are followed and it is set up.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // Honors TZ in images without a time zone database.

	"golang.org/x/sync/errgroup"

	"github.com/rrvieira/syncharr/internal/config"
	"github.com/rrvieira/syncharr/internal/ffsubsync"
	"github.com/rrvieira/syncharr/internal/queue"
	"github.com/rrvieira/syncharr/internal/server"
	"github.com/rrvieira/syncharr/internal/store"
	"github.com/rrvieira/syncharr/internal/summary"
	"github.com/rrvieira/syncharr/web"
)

const (
	// listenAddress keeps syncharr 1's port, which Bazarr's post-processing
	// command calls.
	listenAddress   = ":6766"
	requestTimeout  = 30 * time.Second
	shutdownTimeout = 10 * time.Second
	// versionTimeout bounds asking ffsubsync its version, which takes it a
	// second or two to load.
	versionTimeout = 30 * time.Second
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check that the running syncharr is healthy and exit")
	flag.Parse()
	if *healthcheck {
		os.Exit(probe())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := listenAndRun(ctx)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "syncharr: %v\n", err)
		os.Exit(1)
	}
}

func listenAndRun(ctx context.Context) error {
	ln, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return err
	}
	return run(ctx, os.Getenv, os.Stdout, ln, http.DefaultTransport, web.Assets(), "ffsubsync")
}

// probe asks the syncharr running on this host for its health and returns
// the process exit code, so that the binary does the container's health
// check, as in the images of the other services, which have no curl.
func probe() int {
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://127.0.0.1" + listenAddress + "/api/health")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// run runs syncharr until ctx is done. It reads its configuration with
// getenv, logs to stdout, serves on ln, which it closes, the web UI in
// assets, sends every outgoing request through transport, and syncs with
// the ffsubsync executable at tool.
func run(ctx context.Context, getenv func(string) string, stdout io.Writer, ln net.Listener, transport http.RoundTripper, assets fs.FS, tool string) error {
	defer ln.Close()

	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewTextHandler(stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	logger.Info("syncharr is booting")
	for _, w := range cfg.Warnings {
		logger.Warn(w)
	}

	db, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return err
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Error("closing database", "error", err)
		}
	}()

	runner := ffsubsync.Runner{Path: tool}
	q := queue.New(db, runner, logger)
	daily := summary.New(db, logger)
	l := &live{
		store:   db,
		queue:   q,
		summary: daily,
		http:    &http.Client{Timeout: requestTimeout, Transport: transport},
		logger:  logger,
	}
	if err := l.load(ctx, getenv); err != nil {
		return err
	}

	handler, err := server.New(server.Services{
		Syncs:    q,
		Settings: l,
		Tool:     checkTool(ctx, runner, logger),
	}, assets, logger)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		logger.Info("listening", "address", ln.Addr())
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
	g.Go(func() error {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	})
	g.Go(func() error {
		return q.Run(ctx)
	})
	g.Go(func() error {
		return daily.Run(ctx)
	})

	if err := g.Wait(); !errors.Is(err, context.Canceled) {
		return err
	}
	logger.Info("syncharr stopped")
	return nil
}

// checkTool tells whether ffsubsync can be run. syncharr runs without:
// its syncs fail, telling why, while its page shows the past ones.
func checkTool(ctx context.Context, runner ffsubsync.Runner, logger *slog.Logger) server.Tool {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	v, err := runner.Version(ctx)
	if err != nil {
		logger.Error("ffsubsync can't be run: every sync fails until it can", "error", err)
		return server.Tool{Error: err.Error()}
	}
	logger.Info("ffsubsync found", "version", v)
	tool := server.Tool{Version: v}

	// ffsubsync extracts the subtitles of videos into temporary files. In a
	// read-only container without a tmpfs, it can't, and silently syncs
	// against the audio instead, which is less exact.
	f, err := os.CreateTemp("", "syncharr-*")
	if err != nil {
		tool.Warning = fmt.Sprintf("%s can't be written to, so ffsubsync can't read the subtitles of videos and syncs against their audio, less exactly: mount a tmpfs there", os.TempDir())
		logger.Warn(tool.Warning, "error", err)
		return tool
	}
	_ = f.Close()
	if err := os.Remove(f.Name()); err != nil {
		logger.Warn("removing a temporary file", "error", err)
	}
	return tool
}
