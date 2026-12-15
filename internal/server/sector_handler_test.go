package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
)

const apiSector = "name: alpha\nowner: choice404\nmembers: [{login: friend, role: viewer}]\ntime_quota: {hours: 2, per: day}\n"

func TestSectorAPI(t *testing.T) {
	ctx := context.Background()
	c := clientsFor(t, newTestServer(t, Tokens{}), "")

	applied, err := c.Sectors.Apply(ctx, connect.NewRequest(&cmv1.ApplySectorRequest{SectorYaml: apiSector}))
	if err != nil || applied.Msg.Sector.Owner != "choice404" {
		t.Fatalf("apply %+v %v", applied, err)
	}
	_, err = c.Sectors.Apply(ctx, connect.NewRequest(&cmv1.ApplySectorRequest{SectorYaml: "name: Bad\n"}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("invalid sector code %v", connect.CodeOf(err))
	}
	list, err := c.Sectors.List(ctx, connect.NewRequest(&cmv1.ListSectorsRequest{Login: "friend"}))
	if err != nil || len(list.Msg.Sectors) != 1 {
		t.Fatalf("member list %+v %v", list, err)
	}

	opened, err := c.Sectors.Open(ctx, connect.NewRequest(&cmv1.OpenSessionRequest{Sector: "alpha"}))
	if err != nil || opened.Msg.Session.Stage != "none" || opened.Msg.Session.DeadlineReason != "session_cap" {
		t.Fatalf("open %+v %v", opened, err)
	}
	id := opened.Msg.Session.Id
	_, err = c.Sectors.Handoff(ctx, connect.NewRequest(&cmv1.HandoffRequest{SessionId: id, Agent: "helper", Body: "next: tests"}))
	if err != nil {
		t.Fatal(err)
	}
	ramped, err := c.Sectors.RampDown(ctx, connect.NewRequest(&cmv1.RampDownRequest{Sector: "alpha", InSeconds: 300}))
	if err != nil || ramped.Msg.Session.Stage != "wind_down" || ramped.Msg.Session.DeadlineReason != "admin" {
		t.Fatalf("ramp down %+v %v", ramped, err)
	}
	_, err = c.Sectors.RampDown(ctx, connect.NewRequest(&cmv1.RampDownRequest{Sector: "alpha", Reason: "booking"}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("booking reason by hand code %v", connect.CodeOf(err))
	}
	cleared, err := c.Sectors.RampDown(ctx, connect.NewRequest(&cmv1.RampDownRequest{Sector: "alpha", Clear: true}))
	if err != nil || cleared.Msg.Session.Stage != "none" {
		t.Fatalf("clear %+v %v", cleared, err)
	}
	got, err := c.Sectors.Get(ctx, connect.NewRequest(&cmv1.GetSectorRequest{Name: "alpha"}))
	if err != nil || got.Msg.Session.GetId() != id || len(got.Msg.Handoffs) != 1 {
		t.Fatalf("get %+v %v", got, err)
	}
	if _, err := c.Sectors.End(ctx, connect.NewRequest(&cmv1.EndSessionRequest{SessionId: id})); err != nil {
		t.Fatal(err)
	}
	_, err = c.Sectors.End(ctx, connect.NewRequest(&cmv1.EndSessionRequest{SessionId: id}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("second end code %v", connect.CodeOf(err))
	}
	reopened, err := c.Sectors.Open(ctx, connect.NewRequest(&cmv1.OpenSessionRequest{Sector: "alpha"}))
	if err != nil || len(reopened.Msg.Handoffs) != 1 || reopened.Msg.Handoffs[0].Body != "next: tests" {
		t.Fatalf("reopen %+v %v", reopened, err)
	}
	sessions, err := c.Sectors.ListSessions(ctx, connect.NewRequest(&cmv1.ListSessionsRequest{Sector: "alpha"}))
	if err != nil || len(sessions.Msg.Sessions) != 2 {
		t.Fatalf("sessions %+v %v", sessions, err)
	}
	_, err = c.Sectors.Open(ctx, connect.NewRequest(&cmv1.OpenSessionRequest{Sector: "nope"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("missing sector code %v", connect.CodeOf(err))
	}
}

func TestSectorAPINeedsOperatorToken(t *testing.T) {
	ctx := context.Background()
	url := newTestServer(t, Tokens{Operator: "op", Chair: "ch"})
	_, err := clientsFor(t, url, "ch").Sectors.List(ctx, connect.NewRequest(&cmv1.ListSectorsRequest{}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("chair token code %v", connect.CodeOf(err))
	}
}
