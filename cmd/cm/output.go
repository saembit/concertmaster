package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func printJSON(w io.Writer, msg proto.Message) error {
	b, err := protojson.MarshalOptions{Multiline: true, Indent: "  "}.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode json: %w", err)
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

func shortState(s fmt.Stringer, prefix string) string {
	return strings.ToLower(strings.TrimPrefix(s.String(), prefix))
}

func perfState(s cmv1.PerformanceState) string { return shortState(s, "PERFORMANCE_STATE_") }
func partState(s cmv1.PartState) string        { return shortState(s, "PART_STATE_") }

func ago(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return "-"
	}
	return time.Since(ts.AsTime()).Round(time.Second).String() + " ago"
}

// writeTable renders rows through a tabwriter; tabwriter buffers, so write errors surface at Flush
func writeTable(w io.Writer, header string, rows []string) error {
	var b strings.Builder
	b.WriteString(header + "\n")
	for _, row := range rows {
		b.WriteString(row + "\n")
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := io.WriteString(tw, b.String()); err != nil {
		return err
	}
	return tw.Flush()
}

func printPerformanceTable(w io.Writer, perfs []*cmv1.Performance) error {
	rows := make([]string, 0, len(perfs))
	for _, p := range perfs {
		rows = append(rows, fmt.Sprintf("%s\t%s\t%s\t%s\t%s", p.Id, p.Project, p.ScoreName, perfState(p.State), ago(p.CreatedAt)))
	}
	return writeTable(w, "ID\tPROJECT\tSCORE\tSTATE\tCREATED", rows)
}

func printPerformanceDetail(w io.Writer, p *cmv1.Performance) error {
	header := fmt.Sprintf("Performance %s\n  project  %s\n  score    %s (%s)\n  state    %s\n  created  %s\n  usage    %s\n\n",
		p.Id, p.Project, p.ScoreName, shortHash(p.ScoreHash), perfState(p.State), ago(p.CreatedAt), usageSummary(p.Usage))
	if p.OutputState != "" {
		header = strings.TrimSuffix(header, "\n") + fmt.Sprintf("  output   %s %s\n\n", p.OutputState, outputDetail(p))
	}
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	rows := make([]string, 0, len(p.Parts))
	for _, part := range p.Parts {
		rows = append(rows, fmt.Sprintf("%s\t%s\t%s\t%d/%d\t%s\t%d\t%s\t%s\t%s", part.Id, part.Section, partState(part.State),
			part.Attempt, part.MaxAttempts, dash(part.ChairId), part.ExitCode, dash(part.FailureClass),
			tokens(part.Usage), diffMark(part.HasDiff)))
	}
	if err := writeTable(w, "PART\tSECTION\tSTATE\tATTEMPT\tCHAIR\tEXIT\tCLASS\tTOKENS\tDIFF", rows); err != nil {
		return err
	}
	var outputs strings.Builder
	for _, part := range p.Parts {
		if part.OutputTail == "" {
			continue
		}
		fmt.Fprintf(&outputs, "\n--- %s (attempt %d) output ---\n%s\n", part.Section, part.Attempt, strings.TrimRight(part.OutputTail, "\n"))
	}
	_, err := io.WriteString(w, outputs.String())
	return err
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// usageSummary is the one line spend shown for a performance
func usageSummary(u *cmv1.Usage) string {
	if u == nil || (u.TokensIn == 0 && u.TokensOut == 0 && u.CostMicros == 0) {
		return "-"
	}
	summary := fmt.Sprintf("%s in, %s out, %s cached", compact(u.TokensIn), compact(u.TokensOut), compact(u.TokensCacheRead))
	if u.CostMicros > 0 {
		summary += fmt.Sprintf(", $%.4f", float64(u.CostMicros)/1e6)
	}
	return summary
}

func tokens(u *cmv1.Usage) string {
	if u == nil || u.TokensIn+u.TokensOut == 0 {
		return "-"
	}
	return compact(u.TokensIn + u.TokensOut + u.TokensCacheRead + u.TokensCacheWrite)
}

// compact prints counts like 950, 12.3k, 4.1M
func compact(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	default:
		return fmt.Sprint(n)
	}
}

func diffMark(hasDiff bool) string {
	if hasDiff {
		return "yes"
	}
	return "-"
}

func outputDetail(p *cmv1.Performance) string {
	if p.OutputUrl != "" {
		return p.OutputUrl
	}
	return p.OutputError
}
