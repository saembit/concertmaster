package main

import (
	"os"

	"github.com/saembit/concertmaster/internal/buildinfo"
	"github.com/saembit/concertmaster/internal/client"
	"github.com/spf13/cobra"
)

const defaultServerURL = "http://127.0.0.1:7600"

// globalFlags are shared by every client command
type globalFlags struct {
	serverURL string
	token     string
	isJSON    bool
	logLevel  string
	isLogJSON bool
	caCert    string
}

func newRootCommand() *cobra.Command {
	g := &globalFlags{}
	root := &cobra.Command{
		Use:           "cm",
		Short:         "Concertmaster runs coding agents as an assembly line across machines",
		Version:       buildinfo.String(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetVersionTemplate("{{.Version}}\n")
	flags := root.PersistentFlags()
	flags.StringVar(&g.serverURL, "server", envOr("CM_SERVER", defaultServerURL), "server URL (CM_SERVER)")
	flags.StringVar(&g.token, "token", os.Getenv("CM_TOKEN"), "operator token (CM_TOKEN)")
	flags.BoolVar(&g.isJSON, "json", false, "print JSON")
	flags.StringVar(&g.logLevel, "log-level", envOr("CM_LOG_LEVEL", "info"), "log level (CM_LOG_LEVEL)")
	flags.StringVar(&g.caCert, "ca-cert", os.Getenv("CM_CA_CERT"), "extra CA certificate to trust for the server (CM_CA_CERT)")
	flags.BoolVar(&g.isLogJSON, "log-json", os.Getenv("CM_LOG_JSON") == "1", "log as JSON (CM_LOG_JSON=1)")

	root.AddCommand(
		newVersionCommand(),
		newServerCommand(g),
		newChairCommand(g),
		newDevCommand(g),
		newPerformCommand(g),
		newPsCommand(g),
		newGetCommand(g),
		newCancelCommand(g),
		newDiffCommand(g),
		newChairsCommand(g),
		newScoreCommand(g),
		newStatsCommand(g),
		newSectorCommand(g),
	)
	return root
}

func (g *globalFlags) clients() (client.Clients, error) {
	return client.New(client.Config{ServerURL: g.serverURL, Token: g.token, CACert: g.caCert})
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print build information",
		Run: func(cmd *cobra.Command, _ []string) {
			cmd.Println(buildinfo.String())
		},
	}
}
