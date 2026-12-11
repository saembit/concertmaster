package main

import (
	"fmt"
	"io"
	"os"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/score"
	"github.com/spf13/cobra"
)

func newPsCommand(g *globalFlags) *cobra.Command {
	var (
		project string
		limit   int32
	)
	cmd := &cobra.Command{
		Use:   "ps",
		Short: "List recent performances",
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Performances.List(cmd.Context(), connect.NewRequest(&cmv1.ListPerformancesRequest{Project: project, Limit: limit}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			return printPerformanceTable(cmd.OutOrStdout(), resp.Msg.Performances)
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "only this project")
	cmd.Flags().Int32Var(&limit, "limit", 20, "how many to show")
	return cmd
}

func newGetCommand(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "get <performance-id>",
		Short: "Show a performance, its parts and their output",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Performances.Get(cmd.Context(), connect.NewRequest(&cmv1.GetPerformanceRequest{Id: args[0]}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg.Performance)
			}
			return printPerformanceDetail(cmd.OutOrStdout(), resp.Msg.Performance)
		},
	}
}

func newDiffCommand(g *globalFlags) *cobra.Command {
	var attempt int32
	cmd := &cobra.Command{
		Use:   "diff <part-id>",
		Short: "Print the diff a part left in its workdir",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Performances.GetDiff(cmd.Context(), connect.NewRequest(&cmv1.GetDiffRequest{PartId: args[0], Attempt: attempt}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			if _, err := io.WriteString(cmd.OutOrStdout(), resp.Msg.Diff); err != nil {
				return err
			}
			if resp.Msg.IsTruncated {
				cmd.PrintErrf("diff truncated at %d bytes\n", resp.Msg.SizeBytes)
			}
			return nil
		},
	}
	cmd.Flags().Int32Var(&attempt, "attempt", 0, "attempt to show; 0 is the latest")
	return cmd
}

func newCancelCommand(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <performance-id>",
		Short: "Cancel a performance",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Performances.Cancel(cmd.Context(), connect.NewRequest(&cmv1.CancelPerformanceRequest{Id: args[0]}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg.Performance)
			}
			cmd.Printf("%s %s\n", resp.Msg.Performance.Id, perfState(resp.Msg.Performance.State))
			return nil
		},
	}
}

func newScoreCommand(g *globalFlags) *cobra.Command {
	cmd := &cobra.Command{Use: "score", Short: "Work with score files"}
	cmd.AddCommand(&cobra.Command{
		Use:   "validate <score.yaml>",
		Short: "Check a score locally without contacting the server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			source, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("read score: %w", err)
			}
			plan, err := score.Compile(source)
			if err != nil {
				return err
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), &cmv1.ValidateScoreResponse{IsValid: true, ScoreHash: plan.Hash, Sections: plan.SectionNames()})
			}
			cmd.Printf("ok  %s  %d sections  hash %s\n", plan.Score.Name, len(plan.Score.Sections), shortHash(plan.Hash))
			return nil
		},
	})
	cmd.AddCommand(newScoreApplyCommand(g), newScoreListCommand(g), newScoreRemoveCommand(g))
	return cmd
}
