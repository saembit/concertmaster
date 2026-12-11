package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/internal/instrument"
)

// fakeClaude is a stand in for `claude -p`: it saves the prompt into the workdir as a code change
// and prints a stream-json result with usage, like the real CLI
const fakeClaude = `#!/bin/sh
cat > feature.txt
echo '{"type":"system","subtype":"init","model":"claude-test"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"wrote feature.txt"}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","total_cost_usd":0.02,"usage":{"input_tokens":300,"output_tokens":40,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}'
`

const agentPipeline = `
name: feature
sections:
  - name: code
    instrument: claude-code
    prompt: "Implement {{ .Params.feature }}"
  - name: check
    instrument: shell
    run: grep -q login feature.txt
    needs: [code]
`

func TestAgentPipelineRecordsDiffAndUsage(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte(fakeClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	agent := instrument.CLIAgent{InstrumentName: "claude-code", Args: instrument.ClaudeArgs(bin), NewParser: instrument.NewClaudeParser}
	srv := startServer(t, filepath.Join(t.TempDir(), "cm.db"), "127.0.0.1:0", 5*time.Second)
	startChair(t, srv.addr, "chair_agent", agent)
	ops := operator(t, srv.addr)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	resp, err := ops.Performances.Perform(ctx, connect.NewRequest(&cmv1.PerformRequest{
		ScoreYaml: agentPipeline, Params: map[string]string{"feature": "login"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	perf := waitState(t, srv.addr, resp.Msg.Performance.Id, cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED, 20*time.Second)
	code := perf.Parts[0]
	if !code.HasDiff || code.Usage.TokensIn != 300 || code.Usage.CostMicros != 20000 || code.Usage.Model != "claude-test" {
		t.Fatalf("code part = %+v", code)
	}
	if perf.Usage.TokensOut != 40 || perf.Params["feature"] != "login" {
		t.Fatalf("performance usage %+v params %v", perf.Usage, perf.Params)
	}
	diff, err := ops.Performances.GetDiff(ctx, connect.NewRequest(&cmv1.GetDiffRequest{PartId: code.Id}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff.Msg.Diff, "+Implement login") {
		t.Fatalf("diff = %q", diff.Msg.Diff)
	}
}
