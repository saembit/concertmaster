package server

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/client"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/store/sqlite"
)

const oneSection = "name: s\nsections:\n  - {name: a, instrument: shell, run: 'true'}\n"

func newTestServer(t *testing.T, tokens Tokens) string {
	t.Helper()
	return newTestServerWith(t, func(o *Options) { o.Tokens = tokens })
}

func newTestServerWith(t *testing.T, adjust func(*Options)) string {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "cm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	opts := Options{Engine: engine.New(engine.Options{Store: db, Logger: quiet}), Logger: quiet}
	adjust(&opts)
	srv, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

func clientsFor(t *testing.T, url, token string) client.Clients {
	t.Helper()
	c, err := client.New(client.Config{ServerURL: url, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPerformanceAPI(t *testing.T) {
	ctx := context.Background()
	c := clientsFor(t, newTestServer(t, Tokens{}), "")

	started, err := c.Performances.Perform(ctx, connect.NewRequest(&cmv1.PerformRequest{ScoreYaml: oneSection, Project: "p"}))
	if err != nil {
		t.Fatal(err)
	}
	id := started.Msg.Performance.Id
	if len(started.Msg.Performance.Parts) != 1 {
		t.Fatalf("parts = %d", len(started.Msg.Performance.Parts))
	}
	list, err := c.Performances.List(ctx, connect.NewRequest(&cmv1.ListPerformancesRequest{Project: "p", Limit: 1}))
	if err != nil || len(list.Msg.Performances) != 1 || list.Msg.NextCursor != id {
		t.Fatalf("list = %+v, %v", list, err)
	}
	cancelled, err := c.Performances.Cancel(ctx, connect.NewRequest(&cmv1.CancelPerformanceRequest{Id: id}))
	if err != nil || cancelled.Msg.Performance.State != cmv1.PerformanceState_PERFORMANCE_STATE_CANCELLED {
		t.Fatalf("cancel = %+v, %v", cancelled, err)
	}
	_, err = c.Performances.Cancel(ctx, connect.NewRequest(&cmv1.CancelPerformanceRequest{Id: id}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("second cancel code = %v", connect.CodeOf(err))
	}
	_, err = c.Performances.Get(ctx, connect.NewRequest(&cmv1.GetPerformanceRequest{Id: "perf_missing"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("get missing code = %v", connect.CodeOf(err))
	}
	_, err = c.Performances.Perform(ctx, connect.NewRequest(&cmv1.PerformRequest{ScoreYaml: "name: x\nsections: []\n"}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("invalid score code = %v", connect.CodeOf(err))
	}
}

func TestScoreValidate(t *testing.T) {
	c := clientsFor(t, newTestServer(t, Tokens{}), "")
	ok, err := c.Scores.Validate(context.Background(), connect.NewRequest(&cmv1.ValidateScoreRequest{ScoreYaml: oneSection}))
	if err != nil || !ok.Msg.IsValid || len(ok.Msg.Sections) != 1 {
		t.Fatalf("valid = %+v, %v", ok, err)
	}
	bad, err := c.Scores.Validate(context.Background(), connect.NewRequest(&cmv1.ValidateScoreRequest{ScoreYaml: "name: x\n"}))
	if err != nil || bad.Msg.IsValid || len(bad.Msg.Problems) == 0 {
		t.Fatalf("invalid = %+v, %v", bad, err)
	}
}

func TestTokensSeparateAudiences(t *testing.T) {
	url := newTestServer(t, Tokens{Operator: "op", Chair: "ch"})
	ctx := context.Background()
	lease := connect.NewRequest(&cmv1.LeaseRequest{ChairId: "chair_x", FreeSlots: 1, Instruments: []string{"shell"}})
	if _, err := clientsFor(t, url, "op").Chairs.Lease(ctx, lease); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("operator token on chair API: %v", err)
	}
	if _, err := clientsFor(t, url, "ch").Chairs.Lease(ctx, lease); err != nil {
		t.Fatalf("chair token on chair API: %v", err)
	}
	if _, err := clientsFor(t, url, "").Scores.Validate(ctx, connect.NewRequest(&cmv1.ValidateScoreRequest{ScoreYaml: oneSection})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("no token: %v", err)
	}
}

func TestChairAPIValidation(t *testing.T) {
	c := clientsFor(t, newTestServer(t, Tokens{}), "")
	ctx := context.Background()
	if _, err := c.Chairs.Lease(ctx, connect.NewRequest(&cmv1.LeaseRequest{FreeSlots: 1})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("lease without chair id: %v", err)
	}
	if _, err := c.Chairs.Complete(ctx, connect.NewRequest(&cmv1.CompleteRequest{ChairId: "x", PartId: "y"})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("complete without reason: %v", err)
	}
	stale := &cmv1.HeartbeatRequest{ChairId: "x", PartId: "part_missing", LeaseEpoch: 1}
	if _, err := c.Chairs.Heartbeat(ctx, connect.NewRequest(stale)); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("heartbeat unknown part: %v", err)
	}
}

func TestStatsAPI(t *testing.T) {
	c := clientsFor(t, newTestServer(t, Tokens{}), "")
	ctx := context.Background()
	resp, err := c.Stats.Report(ctx, connect.NewRequest(&cmv1.StatsReportRequest{By: "instrument"}))
	if err != nil || resp.Msg.By != "instrument" || resp.Msg.Totals.Runs != 0 {
		t.Fatalf("report %+v err %v", resp, err)
	}
	for _, bad := range []*cmv1.StatsReportRequest{{By: "colour"}, {SinceSeconds: -1}, {SinceSeconds: 400 * 86400}, {SinceSeconds: 9223372037}, {SinceSeconds: 1<<55 + 1}} {
		if _, err := c.Stats.Report(ctx, connect.NewRequest(bad)); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%+v: err %v", bad, err)
		}
	}
}
