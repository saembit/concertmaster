package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// maxRampdownIn matches the server's limit, and keeps the seconds well inside an int32
const maxRampdownIn = 24 * time.Hour

func newSectorRampdownCommand(g *globalFlags) *cobra.Command {
	var (
		in      time.Duration
		reason  string
		isClear bool
	)
	cmd := &cobra.Command{
		Use:   "rampdown <sector>",
		Short: "Make a sector's open session end sooner, or call an earlier ramp down off with --clear",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if in < 0 || in > maxRampdownIn {
				return fmt.Errorf("--in must be between 0s and %s", maxRampdownIn)
			}
			clients, err := g.clients()
			if err != nil {
				return err
			}
			// #nosec G115 -- bounded by maxRampdownIn above
			seconds := int32(in / time.Second)
			req := &cmv1.RampDownRequest{Sector: args[0], InSeconds: seconds, Reason: reason, Clear: isClear}
			resp, err := clients.Sectors.RampDown(cmd.Context(), connect.NewRequest(req))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			printSession(cmd.OutOrStdout(), resp.Msg.Session)
			return nil
		},
	}
	flags := cmd.Flags()
	flags.DurationVar(&in, "in", 15*time.Minute, "how long from now the session ends")
	flags.StringVar(&reason, "reason", "admin", "admin or mode_switch")
	flags.BoolVar(&isClear, "clear", false, "call off earlier ramp downs, back to the session cap and time quota")
	return cmd
}

func newSectorSessionsCommand(g *globalFlags) *cobra.Command {
	var limit int32
	cmd := &cobra.Command{
		Use:   "sessions <sector>",
		Short: "List a sector's sessions, newest first",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := g.clients()
			if err != nil {
				return err
			}
			req := &cmv1.ListSessionsRequest{Sector: args[0], Limit: limit}
			resp, err := clients.Sectors.ListSessions(cmd.Context(), connect.NewRequest(req))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			rows := make([]string, 0, len(resp.Msg.Sessions))
			for _, s := range resp.Msg.Sessions {
				rows = append(rows, fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", s.Id, s.State, s.Stage,
					ago(s.StartedAt), untilOrEnded(s), dash(s.DeadlineReason+s.EndReason)))
			}
			return writeTable(cmd.OutOrStdout(), "SESSION\tSTATE\tSTAGE\tSTARTED\tENDS\tREASON", rows)
		},
	}
	cmd.Flags().Int32Var(&limit, "limit", 20, "how many sessions to list")
	return cmd
}

// untilOrEnded says how long a running session has left, or that it ended
func untilOrEnded(s *cmv1.Session) string {
	if s.State == "ended" {
		return "ended"
	}
	return "in " + timeUntil(s.DeadlineAt)
}

func timeUntil(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return "-"
	}
	left := time.Until(ts.AsTime()).Round(time.Second)
	if left < 0 {
		return "0s"
	}
	return left.String()
}

func printSession(w io.Writer, s *cmv1.Session) {
	_, _ = fmt.Fprintf(w, "session %s  %s  stage %s  ends in %s (%s)\n",
		s.Id, s.State, s.Stage, timeUntil(s.DeadlineAt), s.DeadlineReason)
}

func printHandoffs(w io.Writer, handoffs []*cmv1.Handoff) {
	for _, h := range handoffs {
		body := strings.ReplaceAll(strings.TrimSpace(h.Body), "\n", "\n    ")
		_, _ = fmt.Fprintf(w, "handoff from %s (%s):\n    %s\n", h.Agent, ago(h.CreatedAt), body)
	}
}
