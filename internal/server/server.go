// Package server wires the API, the engine and the background loops into one running control plane.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/engine"
	"golang.org/x/sync/errgroup"
)

// Loop intervals and shutdown grace
const (
	DefaultReapInterval  = 5 * time.Second
	DefaultSweepInterval = 10 * time.Second
	shutdownGrace        = 10 * time.Second
	readHeaderTimeout    = 10 * time.Second
)

// Options configures a Server
type Options struct {
	Engine        *engine.Engine
	Tokens        Tokens
	Logger        *slog.Logger
	ReapInterval  time.Duration
	SweepInterval time.Duration
}

// Server is the control plane process
type Server struct {
	opts     Options
	handler  http.Handler
	stopping chan struct{}
	stopOnce sync.Once
}

// New builds the HTTP handler and validates options
func New(opts Options) (*Server, error) {
	if opts.Engine == nil {
		return nil, errors.New("server: engine is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.ReapInterval <= 0 {
		opts.ReapInterval = DefaultReapInterval
	}
	if opts.SweepInterval <= 0 {
		opts.SweepInterval = DefaultSweepInterval
	}
	interceptors := connect.WithInterceptors(authInterceptor(opts.Tokens))
	stopping := make(chan struct{})
	mux := http.NewServeMux()
	mux.Handle(cmv1connect.NewPerformanceServiceHandler(&performanceHandler{eng: opts.Engine, log: opts.Logger}, interceptors))
	mux.Handle(cmv1connect.NewChairServiceHandler(&chairHandler{eng: opts.Engine, log: opts.Logger, stopping: stopping}, interceptors))
	mux.Handle(cmv1connect.NewScoreServiceHandler(scoreHandler{}, interceptors))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	return &Server{opts: opts, handler: mux, stopping: stopping}, nil
}

// Handler exposes the HTTP handler, for tests and embedding
func (s *Server) Handler() http.Handler { return s.handler }

// Serve runs the API on ln plus the reaper and sweep loops until ctx ends
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	httpServer := &http.Server{Handler: s.handler, Protocols: protocols, ReadHeaderTimeout: readHeaderTimeout}

	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http serve: %w", err)
		}
		return nil
	})
	group.Go(func() error {
		<-groupCtx.Done()
		// End long polls first, or Shutdown would wait out every held lease call
		s.stopOnce.Do(func() { close(s.stopping) })
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	})
	group.Go(func() error { return s.reapLoop(groupCtx) })
	group.Go(func() error { return s.sweepLoop(groupCtx) })
	return group.Wait()
}

func (s *Server) reapLoop(ctx context.Context) error {
	ticker := time.NewTicker(s.opts.ReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if _, err := s.opts.Engine.ReapExpired(ctx); err != nil && ctx.Err() == nil {
				s.opts.Logger.Error("reap failed", "err", err)
			}
		}
	}
}

func (s *Server) sweepLoop(ctx context.Context) error {
	ticker := time.NewTicker(s.opts.SweepInterval)
	defer ticker.Stop()
	for {
		// Sweep once at boot, then on every tick, so a crash mid transition gets repaired
		if err := s.opts.Engine.SweepActive(ctx); err != nil && ctx.Err() == nil {
			s.opts.Logger.Error("sweep failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
