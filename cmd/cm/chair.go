package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/saembit/concertmaster/internal/chair"
	"github.com/saembit/concertmaster/internal/client"
	"github.com/saembit/concertmaster/internal/ids"
	"github.com/saembit/concertmaster/internal/instrument"
	"github.com/saembit/concertmaster/internal/logging"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/spf13/cobra"
)

type chairFlags struct {
	id           string
	chairToken   string
	labels       []string
	slots        int
	workRoot     string
	configPath   string
	isNoDiffs    bool
	maxDiffBytes int
	leaseWait    time.Duration
	// sandboxRuntime is the docker or podman binary; "none" turns sandboxes off
	sandboxRuntime string
	// agents comes from the config file's agents block
	agents map[string]instrument.AgentConfig
	// openai comes from the config file's openai block, nil when there is none
	openai *instrument.OpenAIConfig
}

// chairConfigFile is the default chair config, used when it exists
const chairConfigFile = "chair.yaml"

func addChairFlags(cmd *cobra.Command, c *chairFlags) {
	flags := cmd.Flags()
	flags.StringVar(&c.id, "id", envOr("CM_CHAIR_ID", defaultChairID()), "chair id (CM_CHAIR_ID)")
	flags.StringSliceVar(&c.labels, "labels", splitEnv("CM_CHAIR_LABELS"), "labels this chair offers (CM_CHAIR_LABELS)")
	flags.IntVar(&c.slots, "slots", chair.DefaultSlots, "parts to run at once")
	flags.StringVar(&c.workRoot, "work-root", envOr("CM_WORK_ROOT", defaultWorkRoot()), "scratch directory for parts (CM_WORK_ROOT)")
	flags.BoolVar(&c.isNoDiffs, "no-diffs", false, "do not record what each part changed in its workdir")
	flags.IntVar(&c.maxDiffBytes, "max-diff-bytes", chair.DefaultMaxDiffBytes, "cut captured diffs at this size")
	flags.StringVar(&c.sandboxRuntime, "sandbox-runtime", envOr("CM_SANDBOX_RUNTIME", "docker"), "container runtime for sandboxed sections, docker or podman; none turns them off (CM_SANDBOX_RUNTIME)")
	flags.DurationVar(&c.leaseWait, "lease-wait", chair.DefaultLeaseWait, "how long a lease call waits on the server for work; 0 polls")
}

func newChairCommand(g *globalFlags) *cobra.Command {
	c := &chairFlags{}
	cmd := &cobra.Command{
		Use:   "chair",
		Short: "Run a chair (worker) that leases and runs parts",
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadAndApply(cmd, c.configPath)
			c.agents, c.openai = cfg.agents, cfg.openai
			return err
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := client.New(client.Config{ServerURL: g.serverURL, Token: c.chairToken, CACert: g.caCert})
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
	configFlag(cmd, &c.configPath, chairConfigFile)
	return cmd
}

func buildChair(g *globalFlags, c *chairFlags, clients client.Clients) (*chair.Chair, error) {
	log, err := logging.New(g.logLevel, g.isLogJSON)
	if err != nil {
		return nil, err
	}
	agents, choices, err := instrument.Agents(c.agents, nil)
	if err != nil {
		return nil, err
	}
	for _, choice := range choices {
		log.Info("agent instrument", "name", choice.Name, "mode", choice.Mode, "command", strings.Join(choice.Command, " "))
	}
	if c.openai != nil {
		inst, err := c.openai.Build(os.Getenv)
		if err != nil {
			return nil, err
		}
		agents = append(agents, inst)
		log.Info("openai instrument", "base_url", inst.BaseURL, "model", inst.DefaultModel)
	}
	runtime, labels := sandboxRuntime(c, log)
	registry, err := instrument.NewRegistry(append([]instrument.Instrument{instrument.Shell{Runtime: runtime, Owner: c.id}}, agents...)...)
	if err != nil {
		return nil, err
	}
	leaseWait := c.leaseWait
	if leaseWait == 0 {
		leaseWait = -1
	}
	return chair.New(chair.Options{
		ID: c.id, Client: clients.Chairs, Instruments: registry, Labels: labels,
		Slots: c.slots, WorkRoot: c.workRoot, Logger: log, CaptureDiffs: !c.isNoDiffs,
		MaxDiffBytes: c.maxDiffBytes, LeaseWait: leaseWait,
		RelayURL: clients.BaseURL, RelayToken: c.chairToken, CACert: g.caCert,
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

// sandboxRuntime finds a working container runtime and adds the label sandboxed sections ask for.
// Leftover containers from a crash are removed before any part runs
func sandboxRuntime(c *chairFlags, log *slog.Logger) (string, []string) {
	labels := slices.Clone(c.labels)
	if c.sandboxRuntime == "" || c.sandboxRuntime == "none" {
		return "", labels
	}
	runtime, err := exec.LookPath(c.sandboxRuntime)
	if err != nil || !instrument.RuntimeWorks(context.Background(), runtime) {
		log.Info("no container runtime, sandboxed sections go to other chairs", "runtime", c.sandboxRuntime)
		return "", labels
	}
	if err := instrument.RemoveLeftovers(context.Background(), runtime, c.id); err != nil {
		log.Warn("could not clear leftover sandbox containers", "err", err)
	}
	if !slices.Contains(labels, score.SandboxLabel) {
		labels = append(labels, score.SandboxLabel)
	}
	log.Info("sandboxes on", "runtime", runtime)
	return runtime, labels
}
