package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/spf13/cobra"
)

func newScoreApplyCommand(g *globalFlags) *cobra.Command {
	var project string
	cmd := &cobra.Command{
		Use:   "apply <score.yaml>",
		Short: "Register a score on the server so its cues (cron, webhook, GitHub issues) start it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			source, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("read score: %w", err)
			}
			clients, err := g.clients()
			if err != nil {
				return err
			}
			req := &cmv1.ApplyScoreRequest{Project: project, ScoreYaml: string(source)}
			resp, err := clients.Scores.Apply(cmd.Context(), connect.NewRequest(req))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			return printRegistration(cmd.OutOrStdout(), resp.Msg.Registration, g.serverURL)
		},
	}
	cmd.Flags().StringVar(&project, "project", "default", "project to register the score under")
	return cmd
}

func printRegistration(w io.Writer, r *cmv1.Registration, serverURL string) error {
	lines := []string{fmt.Sprintf("registered %s/%s  hash %s", r.Project, r.Name, shortHash(r.ScoreHash))}
	for _, c := range r.Cues {
		lines = append(lines, "  cue "+c)
	}
	if r.WebhookPath != "" {
		lines = append(lines, "  webhook POST "+strings.TrimRight(serverURL, "/")+r.WebhookPath)
	}
	if r.WebhookSecret != "" {
		lines = append(lines, "  webhook secret "+r.WebhookSecret+"  (sign \"<unix seconds>.<body>\" with HMAC-SHA256; send X-CM-Timestamp and X-CM-Signature: sha256=<hex>)")
	}
	_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}

func newScoreListCommand(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List registered scores and their cues",
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Scores.List(cmd.Context(), connect.NewRequest(&cmv1.ListScoresRequest{}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			rows := make([]string, 0, len(resp.Msg.Registrations))
			for _, r := range resp.Msg.Registrations {
				rows = append(rows, fmt.Sprintf("%s\t%s\t%s\t%s\t%s", r.Project, r.Name, shortHash(r.ScoreHash),
					dash(strings.Join(r.Cues, "; ")), ago(r.UpdatedAt)))
			}
			return writeTable(cmd.OutOrStdout(), "PROJECT\tSCORE\tHASH\tCUES\tUPDATED", rows)
		},
	}
}

func newScoreRemoveCommand(g *globalFlags) *cobra.Command {
	var project string
	cmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Unregister a score; its cues stop and its performances stay",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			req := &cmv1.RemoveScoreRequest{Project: project, Name: args[0]}
			if _, err := clients.Scores.Remove(cmd.Context(), connect.NewRequest(req)); err != nil {
				return explain(err)
			}
			cmd.Printf("removed %s/%s\n", project, args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "default", "project the score is registered under")
	return cmd
}
