package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/saembit/concertmaster/internal/chair"
	"github.com/saembit/concertmaster/internal/client"
	"github.com/saembit/concertmaster/internal/ids"
	"github.com/saembit/concertmaster/internal/instrument"
	"github.com/saembit/concertmaster/internal/logging"
	"github.com/spf13/cobra"
)

type chairFlags struct {
	id         string
	chairToken string
	labels     []string
	slots      int
	workRoot   string
}

func addChairFlags(cmd *cobra.Command, c *chairFlags) {
	flags := cmd.Flags()
	flags.StringVar(&c.id, "id", envOr("CM_CHAIR_ID", defaultChairID()), "chair id (CM_CHAIR_ID)")
	flags.StringSliceVar(&c.labels, "labels", splitEnv("CM_CHAIR_LABELS"), "labels this chair offers (CM_CHAIR_LABELS)")
	flags.IntVar(&c.slots, "slots", chair.DefaultSlots, "parts to run at once")
	flags.StringVar(&c.workRoot, "work-root", envOr("CM_WORK_ROOT", defaultWorkRoot()), "scratch directory for parts (CM_WORK_ROOT)")
}

func newChairCommand(g *globalFlags) *cobra.Command {
	c := &chairFlags{}
	cmd := &cobra.Command{
		Use:   "chair",
		Short: "Run a chair (worker) that leases and runs parts",
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := client.New(client.Config{ServerURL: g.serverURL, Token: c.chairToken})
			if err != nil {
				return err
			}
			ch, err := buildChair(g, c, clients)
			if err != nil {
				return err
			}
			return ch.Run(cmd.Context())
		},
	}
	addChairFlags(cmd, c)
	cmd.Flags().StringVar(&c.chairToken, "chair-token", os.Getenv("CM_CHAIR_TOKEN"), "chair token (CM_CHAIR_TOKEN)")
	return cmd
}

func buildChair(g *globalFlags, c *chairFlags, clients client.Clients) (*chair.Chair, error) {
	log, err := logging.New(g.logLevel, g.isLogJSON)
	if err != nil {
		return nil, err
	}
	registry, err := instrument.NewRegistry(instrument.Shell{})
	if err != nil {
		return nil, err
	}
	return chair.New(chair.Options{
		ID: c.id, Client: clients.Chairs, Instruments: registry, Labels: c.labels,
		Slots: c.slots, WorkRoot: c.workRoot, Logger: log,
	})
}

func defaultChairID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return ids.New(ids.ChairPrefix)
	}
	return fmt.Sprintf("%s%s", ids.ChairPrefix, strings.ToLower(host))
}

func defaultWorkRoot() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "cm-work")
	}
	return filepath.Join(dir, "cm", "work")
}

func splitEnv(key string) []string {
	raw := os.Getenv(key)
	if raw == "" {
		return nil
	}
	return strings.Split(raw, ",")
}
