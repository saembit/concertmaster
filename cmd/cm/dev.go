package main

import (
	"fmt"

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
			c.agents = cfg.agents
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
			clients, err := client.New(client.Config{ServerURL: "http://" + ln.Addr().String(), Token: s.chairToken})
			if err != nil {
				return err
			}
			ch, err := buildChair(g, c, clients)
			if err != nil {
				return err
			}
			log.Info("dev mode", "server", fmt.Sprintf("http://%s", ln.Addr()), "db", s.dbPath, "chair", c.id)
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
