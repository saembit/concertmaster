package main

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/analytics"
	"github.com/spf13/cobra"
)

func newStatsCommand(g *globalFlags) *cobra.Command {
	var since, by string
	cmd := &cobra.Command{
		Use:     "stats",
		Short:   "Cost, tokens, pass rates, durations and failures over a window",
		Example: "  cm stats\n  cm stats --since 30d --by instrument\n  cm stats --since 24h --by day --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			window, err := parseWindow(since)
			if err != nil {
				return err
			}
			clients, err := g.clients()
			if err != nil {
				return err
			}
			req := &cmv1.StatsReportRequest{SinceSeconds: int64(window / time.Second), By: by}
			resp, err := clients.Stats.Report(cmd.Context(), connect.NewRequest(req))
			if err != nil {
				return explain(err)
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), resp.Msg)
			}
			return printStats(cmd.OutOrStdout(), since, resp.Msg)
		},
	}
	cmd.Flags().StringVar(&since, "since", "7d", "window to look back over, like 24h, 7d or 90d")
	cmd.Flags().StringVar(&by, "by", analytics.BySection, "group runs by "+strings.Join(analytics.Dimensions, ", "))
	return cmd
}

// parseWindow reads a Go duration, plus whole days like 7d
func parseWindow(text string) (time.Duration, error) {
	if days, isDays := strings.CutSuffix(text, "d"); isDays {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("--since %q: want a positive number of days like 7d", text)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	window, err := time.ParseDuration(text)
	if err != nil || window <= 0 {
		return 0, errors.New("--since wants a window like 24h, 7d or 90d")
	}
	return window, nil
}

func printStats(w io.Writer, since string, r *cmv1.StatsReportResponse) error {
	p := r.Performances
	header := fmt.Sprintf("Last %s by %s\nperformances  %d started, %d succeeded, %d failed, %d active  ·  %d pull requests  ·  %s per success\n\n",
		since, r.By, p.Started, p.Succeeded, p.Failed, p.Active, p.PullRequests, dollars(p.CostPerSuccessMicros))
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	rows := make([]string, 0, len(r.Groups)+1)
	for _, g := range r.Groups {
		rows = append(rows, statsRow(g.Key, g))
	}
	rows = append(rows, statsRow("TOTAL", r.Totals))
	columns := strings.ToUpper(r.By) + "\tRUNS\tPASS\tFAILED\tTOKENS\tCOST\tP50\tP95"
	if err := writeTable(w, columns, rows); err != nil {
		return err
	}
	if len(r.Failures) == 0 {
		return nil
	}
	if _, err := io.WriteString(w, "\n"); err != nil {
		return err
	}
	failures := make([]string, 0, len(r.Failures))
	for _, f := range r.Failures {
		failures = append(failures, fmt.Sprintf("%s\t%d\t%s (%s)", f.Class, f.Count, f.ExamplePartId, f.ExamplePerformanceId))
	}
	return writeTable(w, "FAILURE\tCOUNT\tNEWEST", failures)
}

func statsRow(key string, g *cmv1.StatsGroup) string {
	pass := "-"
	if g.Runs > 0 {
		pass = fmt.Sprintf("%.0f%%", 100*float64(g.Ok)/float64(g.Runs))
	}
	return fmt.Sprintf("%s\t%d\t%s\t%d\t%s\t%s\t%s\t%s", key, g.Runs, pass, g.Failed, tokens(g.Usage),
		dollars(g.Usage.GetCostMicros()), shortDuration(g.DurationP50Ms), shortDuration(g.DurationP95Ms))
}

func dollars(micros int64) string {
	if micros == 0 {
		return "-"
	}
	return fmt.Sprintf("$%.2f", float64(micros)/1e6)
}

func shortDuration(ms int64) string {
	if ms == 0 {
		return "-"
	}
	if ms < 100 {
		return strconv.FormatInt(ms, 10) + "ms"
	}
	return time.Duration(ms * int64(time.Millisecond)).Round(time.Second / 10).String()
}
