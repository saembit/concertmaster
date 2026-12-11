// Package e2e runs a real server, real chairs and a real SQLite file in one process
package e2e

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/chair"
	"github.com/saembit/concertmaster/internal/client"
	"github.com/saembit/concertmaster/internal/engine"
	"github.com/saembit/concertmaster/internal/instrument"
	"github.com/saembit/concertmaster/internal/server"
	"github.com/saembit/concertmaster/internal/store/sqlite"
)

const (
	operatorToken = "op-secret"
	chairToken    = "chair-secret"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type runningServer struct {
	addr string
	stop func()
}

// startServer serves the database at dbPath on addr ("127.0.0.1:0" picks a port)
func startServer(t *testing.T, dbPath, addr string, leaseTTL time.Duration) runningServer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.New(engine.Options{Store: db, Logger: quiet, LeaseTTL: leaseTTL})
	srv, err := server.New(server.Options{
		Engine: eng, Logger: quiet, Tokens: server.Tokens{Operator: operatorToken, Chair: chairToken},
		ReapInterval: 100 * time.Millisecond, SweepInterval: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(ctx, ln); err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	stop := func() {
		cancel()
		<-done
		_ = db.Close()
	}
	t.Cleanup(stop)
	return runningServer{addr: ln.Addr().String(), stop: stop}
}

// startChair runs a chair against addr and returns a function that stops it
func startChair(t *testing.T, addr, id string, extra ...instrument.Instrument) context.CancelFunc {
	t.Helper()
	clients, err := client.New(client.Config{ServerURL: "http://" + addr, Token: chairToken})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := instrument.NewRegistry(append([]instrument.Instrument{instrument.Shell{}}, extra...)...)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := chair.New(chair.Options{
		ID: id, Client: clients.Chairs, Instruments: registry, Slots: 2, CaptureDiffs: true,
		WorkRoot: t.TempDir(), PollInterval: 50 * time.Millisecond, Logger: quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ch.Run(ctx)
	}()
	stop := func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func operator(t *testing.T, addr string) client.Clients {
	t.Helper()
	clients, err := client.New(client.Config{ServerURL: "http://" + addr, Token: operatorToken})
	if err != nil {
		t.Fatal(err)
	}
	return clients
}

func perform(t *testing.T, c client.Clients, yaml string) string {
	t.Helper()
	resp, err := c.Performances.Perform(context.Background(), connect.NewRequest(&cmv1.PerformRequest{ScoreYaml: yaml}))
	if err != nil {
		t.Fatalf("perform: %v", err)
	}
	return resp.Msg.Performance.Id
}

// waitState polls until the performance reaches want or the deadline passes
func waitState(t *testing.T, addr, id string, want cmv1.PerformanceState, within time.Duration) *cmv1.Performance {
	t.Helper()
	deadline := time.Now().Add(within)
	var last *cmv1.Performance
	for time.Now().Before(deadline) {
		resp, err := operator(t, addr).Performances.Get(context.Background(), connect.NewRequest(&cmv1.GetPerformanceRequest{Id: id}))
		if err == nil {
			last = resp.Msg.Performance
			if last.State == want {
				return last
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("performance %s never reached %s; last %+v", id, want, last)
	return nil
}

const twoSections = `
name: e2e
sections:
  - name: build
    instrument: shell
    run: echo built > out.txt
  - name: test
    instrument: shell
    needs: [build]
    run: grep -q built out.txt
`

func TestTwoSectionScoreSucceeds(t *testing.T) {
	srv := startServer(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second)
	startChair(t, srv.addr, "chair_one")
	id := perform(t, operator(t, srv.addr), twoSections)
	perf := waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 10*time.Second)
	if len(perf.Parts) != 2 {
		t.Fatalf("parts = %d", len(perf.Parts))
	}
}

func TestAuthIsEnforced(t *testing.T) {
	srv := startServer(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second)
	bad, err := client.New(client.Config{ServerURL: "http://" + srv.addr, Token: chairToken})
	if err != nil {
		t.Fatal(err)
	}
	_, err = bad.Performances.List(context.Background(), connect.NewRequest(&cmv1.ListPerformancesRequest{}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("chair token on operator API: err = %v", err)
	}
}

func TestServerRestartMidPart(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cm.db")
	first := startServer(t, dbPath, "127.0.0.1:0", 10*time.Second)
	addr := first.addr
	startChair(t, addr, "chair_one")
	id := perform(t, operator(t, addr), "name: slow\nsections:\n  - {name: work, instrument: shell, run: sleep 1.5}\n")
	waitState(t, addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_RUNNING, 5*time.Second)

	// The server goes away while the part runs, then comes back on the same address and database
	first.stop()
	time.Sleep(300 * time.Millisecond)
	startServer(t, dbPath, addr, 10*time.Second)
	waitState(t, addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 20*time.Second)
}

func TestChairDiesAndAnotherFinishes(t *testing.T) {
	srv := startServer(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", time.Second)
	stopFirst := startChair(t, srv.addr, "chair_one")
	id := perform(t, operator(t, srv.addr), "name: slow\nsections:\n  - {name: work, instrument: shell, run: sleep 0.5}\n")
	waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_RUNNING, 5*time.Second)

	// Stopping the chair interrupts the part, which must not use up the section's single attempt
	stopFirst()
	startChair(t, srv.addr, "chair_two")
	perf := waitState(t, srv.addr, id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 15*time.Second)
	part := perf.Parts[0]
	if part.ChairId != "chair_two" || part.Attempt != 1 || part.InfraFailures < 1 {
		t.Fatalf("part = chair %s attempt %d infra %d", part.ChairId, part.Attempt, part.InfraFailures)
	}
}
