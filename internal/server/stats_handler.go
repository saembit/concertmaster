package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/analytics"
	"github.com/saembit/concertmaster/internal/convert"
	"github.com/saembit/concertmaster/internal/engine"
)

// Stats window limits
const (
	defaultStatsWindow = 7 * 24 * time.Hour
	maxStatsWindow     = 366 * 24 * time.Hour
)

type statsHandler struct {
	eng *engine.Engine
	log *slog.Logger
}

var _ cmv1connect.StatsServiceHandler = (*statsHandler)(nil)

func (h *statsHandler) Report(ctx context.Context, req *connect.Request[cmv1.StatsReportRequest]) (*connect.Response[cmv1.StatsReportResponse], error) {
	seconds := req.Msg.SinceSeconds
	// Compare before multiplying, so a huge value cannot wrap around into a valid window
	if seconds < 0 || seconds > int64(maxStatsWindow/time.Second) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("since_seconds must be 1 second to 366 days"))
	}
	window := time.Duration(seconds) * time.Second
	if seconds == 0 {
		window = defaultStatsWindow
	}
	by := req.Msg.By
	if by == "" {
		by = analytics.BySection
	}
	report, err := h.eng.Stats(ctx, h.eng.Now().Add(-window), by)
	if err != nil {
		return nil, h.fail(err)
	}
	return connect.NewResponse(toStatsReport(report)), nil
}

func (h *statsHandler) fail(err error) error {
	if errors.Is(err, analytics.ErrDimension) {
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
	h.log.Error("stats failed", "err", err)
	return connect.NewError(connect.CodeInternal, errors.New("stats failed"))
}

func toStatsReport(r analytics.Report) *cmv1.StatsReportResponse {
	out := &cmv1.StatsReportResponse{
		Since: timestamp(r.Since), By: r.By, Totals: toStatsGroup(r.Totals), IsTruncated: r.IsTruncated,
		Performances: &cmv1.StatsPerformances{
			Started: convert.Int32(r.Performances.Started), Succeeded: convert.Int32(r.Performances.Succeeded),
			Failed: convert.Int32(r.Performances.Failed), Cancelled: convert.Int32(r.Performances.Cancelled),
			Active: convert.Int32(r.Performances.Active), PullRequests: convert.Int32(r.Performances.PullRequests),
			CostPerSuccessMicros: r.Performances.CostPerSuccessMicros,
		},
	}
	for _, g := range r.Groups {
		out.Groups = append(out.Groups, toStatsGroup(g))
	}
	for _, f := range r.Failures {
		out.Failures = append(out.Failures, &cmv1.StatsFailure{
			Class: f.Class, Count: convert.Int32(f.Count), ExamplePartId: f.ExamplePart, ExamplePerformanceId: f.ExamplePerformance,
		})
	}
	return out
}

func toStatsGroup(g analytics.Group) *cmv1.StatsGroup {
	return &cmv1.StatsGroup{
		Key: g.Key, Runs: convert.Int32(g.Runs), Ok: convert.Int32(g.OK), Failed: convert.Int32(g.Failed),
		Usage: toUsage(g.Usage), DurationP50Ms: g.DurationP50.Milliseconds(), DurationP95Ms: g.DurationP95.Milliseconds(),
	}
}
