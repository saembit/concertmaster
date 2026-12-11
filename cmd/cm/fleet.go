package main

import (
	"fmt"
	"io"
	"strings"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/spf13/cobra"
)

func newChairsCommand(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "chairs",
		Short: "List the chairs this server has seen",
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Fleet.ListChairs(cmd.Context(), connect.NewRequest(&cmv1.ListChairsRequest{}))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			return printChairTable(cmd.OutOrStdout(), resp.Msg.Chairs)
		},
	}
}

func printChairTable(w io.Writer, chairs []*cmv1.ChairInfo) error {
	rows := make([]string, 0, len(chairs))
	for _, c := range chairs {
		rows = append(rows, fmt.Sprintf("%s\t%d\t%s\t%s\t%s",
			c.Id, c.Running, dash(strings.Join(c.Labels, ",")), dash(strings.Join(c.Instruments, ",")), ago(c.LastSeenAt)))
	}
	return writeTable(w, "CHAIR\tRUNNING\tLABELS\tINSTRUMENTS\tSEEN", rows)
}
