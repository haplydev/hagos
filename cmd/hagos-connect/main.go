// hagos-connect is the small server behind hagos connect. It holds the key
// of the hagos-bot GitHub App, takes its webhooks, and passes each mention
// to the hub of the person who wrote it. See docs/connect-plan.md.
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
)

// answerTime is the most time an answer that a hub asks for may take.
const answerTime = 20 * time.Second

func main() {
	path := flag.String("config", "connect.toml", "the config file")
	check := flag.Bool("check", false, "check the config, the key and the database, and stop")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "hagos-connect takes only -config and -check")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, *path, *check, log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, path string, check bool, log *slog.Logger) (err error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	gh, err := newGitHub(cfg.App, "https://api.github.com")
	if err != nil {
		return err
	}
	st, err := openStore(cfg.DB)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.close()) }()
	if check {
		if err := gh.app.Check(ctx); err != nil {
			return err
		}
		fmt.Println("ok")
		return nil
	}

	s := newServer(cfg, st, gh, log)
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	// The hubs that wait hang up at once when it stops.
	reqs, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	srv := &http.Server{
		Handler:           s.handler(),
		BaseContext:       func(net.Listener) context.Context { return reqs },
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       pollWait + 5*time.Second, // when it ends, Go hangs up on a hub that waits
		WriteTimeout:      pollWait + 30*time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	ran := make(chan struct{})
	runCtx, stopRun := context.WithCancel(ctx)
	go func() { defer close(ran); s.run(runCtx) }()
	defer func() { stopRun(); <-ran }()

	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("listening", "addr", ln.Addr().String(), "app", cfg.App.Slug, "accounts", cfg.Accounts)
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	hangUp()
	// Longer than an answer may take: one that is cut off is noted as said,
	// but may not be on GitHub.
	end, cancel := context.WithTimeout(context.Background(), answerTime+5*time.Second)
	defer cancel()
	return srv.Shutdown(end)
}
