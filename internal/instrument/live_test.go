//go:build unix

package instrument

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// TestLiveACPHandshake checks a real installed adapter speaks the protocol this client expects.
// It only runs initialize and session/new, so it spends no tokens. Opt in with
// CM_LIVE_ACP="claude-code-acp" (or any adapter command line)
func TestLiveACPHandshake(t *testing.T) {
	command := strings.Fields(os.Getenv("CM_LIVE_ACP"))
	if len(command) == 0 {
		t.Skip("set CM_LIVE_ACP to an adapter command to run")
	}
	workdir := t.TempDir()
	client, err := newACPClient(workdir, PermissionsReadOnly, newTailBuffer(4096))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// #nosec G702 -- the developer opting in names the adapter to run
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = workdir
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = client.output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	conn := acp.NewClientSideConnection(client, stdin, stdout)
	conn.SetLogger(quietLogger)
	init, err := conn.Initialize(ctx, acp.InitializeRequest{
		ProtocolVersion:    acp.ProtocolVersionNumber,
		ClientCapabilities: acp.ClientCapabilities{Fs: acp.FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true}},
	})
	if err != nil {
		t.Fatalf("initialize: %v (stderr %s)", err, client.output.String())
	}
	session, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: client.workdir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatalf("new session: %v (stderr %s)", err, client.output.String())
	}
	var models []string
	for _, opt := range session.ConfigOptions {
		if opt.Select != nil && opt.Select.Category != nil && *opt.Select.Category == acp.SessionConfigOptionCategoryModel {
			models = append(models, string(opt.Select.CurrentValue))
		}
	}
	t.Logf("protocol %v, session %s, model option %v", init.ProtocolVersion, session.SessionId, models)
}
