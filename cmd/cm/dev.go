package main

import (
	"github.com/saembit/concertmaster/internal/client"
	"github.com/saembit/concertmaster/internal/logging"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
)

func newDevCommand(g *globalFlags) *cobra.Command {
	s := &serverFlags{}
	c := &chairFlags{}
	cmd := &cobra.Command{
		Use:   "dev",
		Short: "Run a server and a local chair in one process, for laptops and trying things out",
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadAndApply(cmd, s.configPath)
			c.agents, c.openai, s.notify = cfg.agents, cfg.openai, cfg.notify
			return err
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			log, err := logging.New(g.logLevel, g.isLogJSON)
			if err != nil {
				return err
			}
			srv, ln, closeDB, err := buildServer(cmd.Context(), s, log)
			if err != nil {
				return err
			}
			defer closeDB()
			// A dev server with its own certificate is trusted by its chair through that certificate
			caCert := g.caCert
			if s.tlsCert != "" && caCert == "" {
				caCert = s.tlsCert
			}
			g.caCert = caCert
			c.chairToken = s.chairToken
			url := s.scheme() + "://" + ln.Addr().String()
			clients, err := client.New(client.Config{ServerURL: url, Token: s.chairToken, CACert: caCert})
			if err != nil {
				return err
			}
			ch, err := buildChair(g, c, clients)
			if err != nil {
				return err
			}
			log.Info("dev mode", "server", url, "db", s.dbPath, "chair", c.id)
			group, ctx := errgroup.WithContext(cmd.Context())
			group.Go(func() error { return srv.Serve(ctx, ln) })
			group.Go(func() error { return ch.Run(ctx) })
			return group.Wait()
		},
	}
	addServerFlags(cmd, s)
	addChairFlags(cmd, c)
	configFlag(cmd, &s.configPath, "dev.yaml")
	return cmd
}
