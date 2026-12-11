package server

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
)

func leaseRequest(wait int32) *connect.Request[cmv1.LeaseRequest] {
	return connect.NewRequest(&cmv1.LeaseRequest{ChairId: "c1", FreeSlots: 1, Instruments: []string{"shell"}, WaitSeconds: wait})
}

func TestLongPollWakesWhenWorkArrives(t *testing.T) {
	url := newTestServer(t, Tokens{})
	c := clientsFor(t, url, "")
	ctx := context.Background()
	time.AfterFunc(300*time.Millisecond, func() {
		_, err := c.Performances.Perform(ctx, connect.NewRequest(&cmv1.PerformRequest{ScoreYaml: oneSection}))
		if err != nil {
			t.Errorf("perform: %v", err)
		}
	})
	started := time.Now()
	resp, err := c.Chairs.Lease(ctx, leaseRequest(10))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Msg.Assignments) != 1 {
		t.Fatalf("got %d assignments", len(resp.Msg.Assignments))
	}
	if waited := time.Since(started); waited < 200*time.Millisecond || waited > 5*time.Second {
		t.Fatalf("lease returned after %s; it should have waited for the perform and no longer", waited)
	}
}

func TestLongPollTimesOutEmpty(t *testing.T) {
	url := newTestServer(t, Tokens{})
	c := clientsFor(t, url, "")
	started := time.Now()
	resp, err := c.Chairs.Lease(context.Background(), leaseRequest(1))
	if err != nil || len(resp.Msg.Assignments) != 0 {
		t.Fatalf("assignments %d err %v", len(resp.Msg.Assignments), err)
	}
	if waited := time.Since(started); waited < 900*time.Millisecond {
		t.Fatalf("returned after %s, before the 1s wait", waited)
	}
}

func TestZeroWaitReturnsAtOnce(t *testing.T) {
	url := newTestServer(t, Tokens{})
	c := clientsFor(t, url, "")
	started := time.Now()
	if _, err := c.Chairs.Lease(context.Background(), leaseRequest(0)); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(started); waited > time.Second {
		t.Fatalf("zero wait held the call %s", waited)
	}
}

func TestLongPollCarriesPromptAndModel(t *testing.T) {
	url := newTestServer(t, Tokens{})
	c := clientsFor(t, url, "")
	ctx := context.Background()
	score := "name: p\nsections:\n  - {name: code, instrument: codex, prompt: 'Do {{ .Params.task }}', model: gpt-x, permissions: full}\n"
	_, err := c.Performances.Perform(ctx, connect.NewRequest(&cmv1.PerformRequest{ScoreYaml: score, Params: map[string]string{"task": "it"}}))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Chairs.Lease(ctx, connect.NewRequest(&cmv1.LeaseRequest{ChairId: "c1", FreeSlots: 1, Instruments: []string{"codex"}}))
	if err != nil || len(resp.Msg.Assignments) != 1 {
		t.Fatalf("lease %v %v", resp, err)
	}
	a := resp.Msg.Assignments[0]
	if a.Prompt != "Do it" || a.Model != "gpt-x" || a.Permissions != "full" || a.Attempt != 1 {
		t.Fatalf("assignment %+v", a)
	}
}
