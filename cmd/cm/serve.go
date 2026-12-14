package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/logging"
	"github.com/saembit/concertmaster/internal/notify"
	"github.com/saembit/concertmaster/internal/relay"
	"github.com/saembit/concertmaster/internal/server"
	"github.com/saembit/concertmaster/internal/store/sqlite"
	"github.com/spf13/cobra"
)

type serverFlags struct {
	listen        string
	dbPath        string
	operatorToken string
	chairToken    string
	leaseTTL      time.Duration
	configPath    string
	relayDir      string
	isNoRelay     bool
	isLocalRepos  bool
	tlsCert       string
	tlsKey        string
	dailyUSD      float64
	githubSecret  string
	githubToken   string
	// notify comes from the config file's notify block; there is no flag for it
	notify []notify.Target
}

func addServerFlags(cmd *cobra.Command, s *serverFlags) {
	flags := cmd.Flags()
	flags.StringVar(&s.listen, "listen", envOr("CM_LISTEN", "127.0.0.1:7600"), "listen address (CM_LISTEN)")
	flags.StringVar(&s.dbPath, "db", envOr("CM_DB", defaultDBPath()), "SQLite database path (CM_DB)")
	flags.StringVar(&s.operatorToken, "operator-token", os.Getenv("CM_OPERATOR_TOKEN"), "token for operator API calls (CM_OPERATOR_TOKEN)")
	flags.StringVar(&s.chairToken, "chair-token", os.Getenv("CM_CHAIR_TOKEN"), "token chairs present (CM_CHAIR_TOKEN)")
	flags.DurationVar(&s.leaseTTL, "lease-ttl", engine.DefaultLeaseTTL, "lease lifetime without a heartbeat")
	flags.StringVar(&s.relayDir, "relay-dir", os.Getenv("CM_RELAY_DIR"), "git relay directory, next to the database by default (CM_RELAY_DIR)")
	flags.BoolVar(&s.isNoRelay, "no-relay", false, "run without the git relay; chairs fall back to local scratch dirs")
	flags.BoolVar(&s.isLocalRepos, "allow-local-workspaces", false, "let scores fetch workspaces from paths on the server, not just https and ssh")
	flags.StringVar(&s.githubSecret, "github-webhook-secret", os.Getenv("CM_GITHUB_WEBHOOK_SECRET"), "secret of the GitHub webhook that sends issue events to /hooks/github (CM_GITHUB_WEBHOOK_SECRET)")
	flags.StringVar(&s.githubToken, "github-token", os.Getenv("CM_GITHUB_TOKEN"), "token that pushes branches and opens pull requests for scores with a github_pr output (CM_GITHUB_TOKEN)")
	flags.Float64Var(&s.dailyUSD, "daily-usd", 0, "stop leasing once a day's recorded spend (UTC) reaches this many dollars; 0 is no cap")
	flags.StringVar(&s.tlsCert, "tls-cert", os.Getenv("CM_TLS_CERT"), "TLS certificate PEM file (CM_TLS_CERT)")
	flags.StringVar(&s.tlsKey, "tls-key", os.Getenv("CM_TLS_KEY"), "TLS private key PEM file (CM_TLS_KEY)")
}

// scheme is the URL scheme the server answers on
func (s *serverFlags) scheme() string {
	if s.tlsCert != "" {
		return "https"
	}
	return "http"
}

// buildRelay opens the git relay, or returns nil when it is turned off or git is missing
func buildRelay(s *serverFlags, log *slog.Logger) *relay.Relay {
	if s.isNoRelay {
		return nil
	}
	dir := s.relayDir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(s.dbPath), "relay")
	}
	r, err := relay.New(dir, relay.Options{AllowLocal: s.isLocalRepos})
	if err != nil {
		log.Warn("git relay off; sections share a scratch dir on one chair", "err", err)
		return nil
	}
	log.Info("git relay on", "dir", dir)
	return r
}

// serverConfigFile is the default server config, used when it exists
const serverConfigFile = "server.yaml"

func newServerCommand(g *globalFlags) *cobra.Command {
	s := &serverFlags{}
	var cfg fileConfig
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Run the control plane",
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			var err error
			cfg, err = loadAndApply(cmd, s.configPath)
			s.notify = cfg.notify
			return err
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			log, err := logging.New(g.logLevel, g.isLogJSON)
			if err != nil {
				return err
			}
			cfg.warnIfShared(log)
			srv, ln, closeDB, err := buildServer(cmd.Context(), s, log)
			if err != nil {
				return err
			}
			defer closeDB()
			log.Info("server listening", "addr", ln.Addr().String(), "scheme", s.scheme(), "db", s.dbPath)
			return srv.Serve(cmd.Context(), ln)
		},
	}
	addServerFlags(cmd, s)
	configFlag(cmd, &s.configPath, serverConfigFile)
	return cmd
}

// buildServer opens the store, builds the engine and server and binds the listener
func buildServer(ctx context.Context, s *serverFlags, log *slog.Logger) (*server.Server, net.Listener, func(), error) {
	tokens := server.Tokens{Operator: s.operatorToken, Chair: s.chairToken}
	if err := checkExposure(s.listen, tokens); err != nil {
		return nil, nil, nil, err
	}
	if (s.tlsCert == "") != (s.tlsKey == "") {
		return nil, nil, nil, errors.New("--tls-cert and --tls-key go together")
	}
	if err := os.MkdirAll(filepath.Dir(s.dbPath), 0o750); err != nil {
		return nil, nil, nil, fmt.Errorf("create data dir: %w", err)
	}
	db, err := sqlite.Open(ctx, s.dbPath)
	if err != nil {
		return nil, nil, nil, err
	}
	closeDB := func() {
		if err := db.Close(); err != nil {
			log.Error("close database", "err", err)
		}
	}
	if s.dailyUSD < 0 {
		closeDB()
		return nil, nil, nil, errors.New("--daily-usd cannot be negative")
	}
	if err := notify.Validate(s.notify); err != nil {
		closeDB()
		return nil, nil, nil, fmt.Errorf("config notify block: %w", err)
	}
	eng := engine.New(engine.Options{Store: db, Logger: log, LeaseTTL: s.leaseTTL, DailyUSD: s.dailyUSD, Notify: s.notify})
	srv, err := server.New(server.Options{
		Engine: eng, Tokens: tokens, Logger: log, Relay: buildRelay(s, log), TLSCert: s.tlsCert, TLSKey: s.tlsKey,
		GitHubWebhookSecret: s.githubSecret, GitHubToken: s.githubToken, Notify: s.notify,
	})
	if err != nil {
		closeDB()
		return nil, nil, nil, err
	}
	ln, err := net.Listen("tcp", s.listen)
	if err != nil {
		closeDB()
		return nil, nil, nil, fmt.Errorf("listen %s: %w", s.listen, err)
	}
	if tokens.IsOpen() {
		log.Warn("running without tokens; only safe on a loopback address", "listen", s.listen)
	}
	if s.tlsCert == "" && !isLoopback(s.listen) {
		log.Warn("serving plain HTTP off loopback; tokens cross the network in the clear unless a VPN or proxy wraps it", "listen", s.listen)
	}
	return srv, ln, closeDB, nil
}

// checkExposure refuses to serve an unauthenticated API on anything but loopback
func checkExposure(listen string, tokens server.Tokens) error {
	if !tokens.IsOpen() {
		return nil
	}
	if _, _, err := net.SplitHostPort(listen); err != nil {
		return fmt.Errorf("listen address %q: %w", listen, err)
	}
	if isLoopback(listen) {
		return nil
	}
	return errors.New("refusing to listen on a non loopback address without both --operator-token and --chair-token")
}

func defaultDBPath() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return "cm.db"
	}
	return filepath.Join(dir, ".local", "share", "cm", "cm.db")
}

// isLoopback reports whether a listen address only takes local connections
func isLoopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
