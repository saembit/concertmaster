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
	"github.com/saembit/concertmaster/internal/notify"
	"github.com/saembit/concertmaster/internal/relay"
	"golang.org/x/sync/errgroup"
)

// Loop intervals and shutdown grace
const (
	DefaultReapInterval  = 5 * time.Second
	DefaultSweepInterval = 10 * time.Second
	DefaultCueInterval   = 30 * time.Second
	// DefaultRampdownInterval is how often sessions are moved along the ramp down ladder
	DefaultRampdownInterval = 5 * time.Second
	shutdownGrace           = 10 * time.Second
	readHeaderTimeout       = 10 * time.Second
)

// Options configures a Server
type Options struct {
	Engine        *engine.Engine
	Tokens        Tokens
	Logger        *slog.Logger
	ReapInterval  time.Duration
	SweepInterval time.Duration
	// Relay serves workspaces to chairs; nil runs without one, and chairs fall back to scratch dirs
	Relay *relay.Relay
	// TLSCert and TLSKey serve HTTPS when both are set
	TLSCert string
	TLSKey  string
	// GitHubWebhookSecret turns on POST /hooks/github
	GitHubWebhookSecret string
	// CueInterval is how often cron cues are checked
	CueInterval time.Duration
	// Now is the clock hook signatures are checked against; nil means time.Now
	Now func() time.Time
	// GitHubToken opens pull requests for scores with a github_pr output
	GitHubToken string
	// GitHubAPI and GitHubGitURL point at GitHub; empty means github.com
	GitHubAPI    string
	GitHubGitURL func(repo string) string
	// OutputInterval is how often pending outputs are delivered
	OutputInterval time.Duration
	// Notify are the targets notifications go to; the engine must be built with the same list
	Notify []notify.Target
	// NotifyInterval is how often the outbox is checked
	NotifyInterval time.Duration
	// RampdownInterval is how often sector sessions are moved along the ramp down ladder
	RampdownInterval time.Duration
}

// Server is the control plane process
type Server struct {
	opts     Options
	handler  http.Handler
	stopping chan struct{}
	stopOnce sync.Once
	hooks    *hooks
	outputs  *outputs
	notify   *dispatcher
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
	if opts.CueInterval <= 0 {
		opts.CueInterval = DefaultCueInterval
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.OutputInterval <= 0 {
		opts.OutputInterval = DefaultOutputPeriod
	}
	if opts.NotifyInterval <= 0 {
		opts.NotifyInterval = DefaultNotifyInterval
	}
	if opts.RampdownInterval <= 0 {
		opts.RampdownInterval = DefaultRampdownInterval
	}
	if opts.GitHubAPI == "" {
		opts.GitHubAPI = DefaultGitHubAPI
	}
	if opts.GitHubGitURL == nil {
		opts.GitHubGitURL = DefaultGitHubGitURL
	}
	interceptors := connect.WithInterceptors(authInterceptor(opts.Tokens))
	stopping := make(chan struct{})
	mux := http.NewServeMux()
	start := &starter{eng: opts.Engine, relay: opts.Relay, log: opts.Logger}
	mux.Handle(cmv1connect.NewPerformanceServiceHandler(&performanceHandler{eng: opts.Engine, log: opts.Logger, starter: start}, interceptors))
	mux.Handle(cmv1connect.NewChairServiceHandler(&chairHandler{eng: opts.Engine, log: opts.Logger, stopping: stopping, relay: opts.Relay}, interceptors))
	mux.Handle(cmv1connect.NewFleetServiceHandler(&fleetHandler{eng: opts.Engine, log: opts.Logger}, interceptors))
	if opts.Relay != nil {
		mux.Handle(relay.URLPrefix, relayAuth(opts.Tokens, opts.Relay.Handler()))
	}
	mux.Handle(cmv1connect.NewScoreServiceHandler(&scoreHandler{eng: opts.Engine, log: opts.Logger}, interceptors))
	mux.Handle(cmv1connect.NewStatsServiceHandler(&statsHandler{eng: opts.Engine, log: opts.Logger}, interceptors))
	mux.Handle(cmv1connect.NewSectorServiceHandler(&sectorHandler{eng: opts.Engine, log: opts.Logger}, interceptors))
	srv := &Server{opts: opts, stopping: stopping}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	srv.hooks = &hooks{
		eng: opts.Engine, starter: start, log: opts.Logger, githubSecret: opts.GitHubWebhookSecret,
		now: opts.Now, baseCtx: baseCtx, cancel: baseCancel, inFlight: map[string]bool{}, cronHolds: map[string]cronHold{},
	}
	srv.hooks.routes(mux)
	srv.notify = newDispatcher(opts.Engine, opts.Logger, opts.Notify)
	srv.outputs = &outputs{
		eng: opts.Engine, relay: opts.Relay, log: opts.Logger, token: opts.GitHubToken, api: opts.GitHubAPI,
		gitURL: opts.GitHubGitURL, http: &http.Client{}, retryBase: 3 * opts.OutputInterval,
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	srv.handler = mux
	return srv, nil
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
		if err := s.serveHTTP(httpServer, ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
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
	group.Go(func() error { return s.cueLoop(groupCtx) })
	group.Go(func() error { return s.outputLoop(groupCtx) })
	group.Go(func() error { return every(groupCtx, s.opts.NotifyInterval, s.notify.tick) })
	group.Go(func() error { return s.sweepLoop(groupCtx) })
	group.Go(func() error { return every(groupCtx, s.opts.RampdownInterval, s.sweepRampdown) })
	err := group.Wait()
	// Cue starts still running end with the server
	s.hooks.close()
	return err
}

// every runs fn each interval until ctx ends
func every(ctx context.Context, interval time.Duration, fn func(context.Context)) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			fn(ctx)
		}
	}
}

func (s *Server) outputLoop(ctx context.Context) error {
	ticker := time.NewTicker(s.opts.OutputInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.outputs.deliverPending(ctx)
		}
	}
}

func (s *Server) cueLoop(ctx context.Context) error {
	ticker := time.NewTicker(s.opts.CueInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.hooks.fireCrons(ctx)
		}
	}
}

// serveHTTP serves TLS when a certificate is configured; HTTP/2 then comes from ALPN
func (s *Server) serveHTTP(httpServer *http.Server, ln net.Listener) error {
	if s.opts.TLSCert != "" && s.opts.TLSKey != "" {
		httpServer.Protocols.SetHTTP2(true)
		return httpServer.ServeTLS(ln, s.opts.TLSCert, s.opts.TLSKey)
	}
	return httpServer.Serve(ln)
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

func (s *Server) sweepRampdown(ctx context.Context) {
	if _, err := s.opts.Engine.SweepRampdown(ctx); err != nil && ctx.Err() == nil {
		s.opts.Logger.Error("ramp down sweep failed", "err", err)
	}
}
