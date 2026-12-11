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
}

func addServerFlags(cmd *cobra.Command, s *serverFlags) {
	flags := cmd.Flags()
	flags.StringVar(&s.listen, "listen", envOr("CM_LISTEN", "127.0.0.1:7600"), "listen address (CM_LISTEN)")
	flags.StringVar(&s.dbPath, "db", envOr("CM_DB", defaultDBPath()), "SQLite database path (CM_DB)")
	flags.StringVar(&s.operatorToken, "operator-token", os.Getenv("CM_OPERATOR_TOKEN"), "token for operator API calls (CM_OPERATOR_TOKEN)")
	flags.StringVar(&s.chairToken, "chair-token", os.Getenv("CM_CHAIR_TOKEN"), "token chairs present (CM_CHAIR_TOKEN)")
	flags.DurationVar(&s.leaseTTL, "lease-ttl", engine.DefaultLeaseTTL, "lease lifetime without a heartbeat")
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
			log.Info("server listening", "addr", ln.Addr().String(), "db", s.dbPath)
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
	eng := engine.New(engine.Options{Store: db, Logger: log, LeaseTTL: s.leaseTTL})
	srv, err := server.New(server.Options{Engine: eng, Tokens: tokens, Logger: log})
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
	return srv, ln, closeDB, nil
}

// checkExposure refuses to serve an unauthenticated API on anything but loopback
func checkExposure(listen string, tokens server.Tokens) error {
	if !tokens.IsOpen() {
		return nil
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("listen address %q: %w", listen, err)
	}
	ip := net.ParseIP(host)
	if host == "localhost" || (ip != nil && ip.IsLoopback()) {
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
