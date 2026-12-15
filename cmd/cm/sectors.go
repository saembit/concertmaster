package main

import (
	"fmt"
	"os"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/spf13/cobra"
)

func newSectorCommand(g *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sector",
		Short: "Manage sectors (per person units on a shared fleet) and their sessions",
	}
	cmd.AddCommand(
		newSectorApplyCommand(g),
		newSectorListCommand(g),
		newSectorGetCommand(g),
		newSectorOpenCommand(g),
		newSectorEndCommand(g),
		newSectorRampdownCommand(g),
		newSectorSessionsCommand(g),
	)
	return cmd
}

func newSectorApplyCommand(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "apply <sector.yaml>",
		Short: "Create or replace a sector; an open session keeps its old config until it ends",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			source, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("read sector: %w", err)
			}
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Sectors.Apply(cmd.Context(), connect.NewRequest(&cmv1.ApplySectorRequest{SectorYaml: string(source)}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			cmd.Printf("applied %s  owner %s  hash %s\n", resp.Msg.Sector.Name, resp.Msg.Sector.Owner, shortHash(resp.Msg.Sector.ConfigHash))
			return nil
		},
	}
}

func newSectorListCommand(g *globalFlags) *cobra.Command {
	var login string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List sectors",
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Sectors.List(cmd.Context(), connect.NewRequest(&cmv1.ListSectorsRequest{Login: login}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			rows := make([]string, 0, len(resp.Msg.Sectors))
			for _, s := range resp.Msg.Sectors {
				rows = append(rows, fmt.Sprintf("%s\t%s\t%s\t%s", s.Name, s.Owner, shortHash(s.ConfigHash), ago(s.UpdatedAt)))
			}
			return writeTable(cmd.OutOrStdout(), "SECTOR\tOWNER\tHASH\tUPDATED", rows)
		},
	}
	cmd.Flags().StringVar(&login, "login", "", "only sectors this GitHub login owns or is a member of")
	return cmd
}

func newSectorGetCommand(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "get <sector>",
		Short: "Show a sector, its open session and the latest handoffs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Sectors.Get(cmd.Context(), connect.NewRequest(&cmv1.GetSectorRequest{Name: args[0]}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			out := cmd.OutOrStdout()
			cmd.Printf("sector %s  owner %s  hash %s\n", resp.Msg.Sector.Name, resp.Msg.Sector.Owner, shortHash(resp.Msg.Sector.ConfigHash))
			if resp.Msg.Session != nil {
				printSession(out, resp.Msg.Session)
			}
			printHandoffs(out, resp.Msg.Handoffs)
			return nil
		},
	}
}

func newSectorOpenCommand(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "open <sector>",
		Short: "Load a sector, or show the session already open, with the handoffs to pick up from",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Sectors.Open(cmd.Context(), connect.NewRequest(&cmv1.OpenSessionRequest{Sector: args[0]}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			printSession(cmd.OutOrStdout(), resp.Msg.Session)
			printHandoffs(cmd.OutOrStdout(), resp.Msg.Handoffs)
			return nil
		},
	}
}

func newSectorEndCommand(g *globalFlags) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   "end <session-id>",
		Short: "End a session early",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			req := &cmv1.EndSessionRequest{SessionId: args[0], Reason: reason}
			if _, err := clients.Sectors.End(cmd.Context(), connect.NewRequest(req)); err != nil {
				return explain(err)
			}
			cmd.Printf("ended %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "logout", "why the session ended")
	return cmd
}
