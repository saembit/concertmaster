//go:build unix

package instrument

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

// The test binary doubles as a fake ACP agent when FAKE_ACP_AGENT is set, so tests drive a real
// process over real pipes without needing claude or codex installed. It must not start with CM_,
// since parts never see CM_ variables
const fakeACPEnv = "FAKE_ACP_AGENT"

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeACPEnv); mode != "" {
		runFakeAgent(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type fakeAgent struct {
	mode string
	conn *acp.AgentSideConnection
	cwd  string
}

func runFakeAgent(mode string) {
	agent := &fakeAgent{mode: mode}
	agent.conn = acp.NewAgentSideConnection(agent, os.Stdout, os.Stdin)
	<-agent.conn.Done()
}

func (a *fakeAgent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber}, nil
}

func (a *fakeAgent) NewSession(_ context.Context, req acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	a.cwd = req.Cwd
	category := acp.SessionConfigOptionCategoryModel
	models := acp.SessionConfigSelectOptionsUngrouped{{Name: "Fast", Value: "fast"}, {Name: "Smart", Value: "smart"}}
	return acp.NewSessionResponse{
		SessionId: "s1",
		ConfigOptions: []acp.SessionConfigOption{{Select: &acp.SessionConfigOptionSelect{
			Id: "model", Name: "Model", Category: &category, CurrentValue: "fast", Type: "select",
			Options: acp.SessionConfigSelectOptions{Ungrouped: &models},
		}}},
	}, nil
}

func (a *fakeAgent) SetSessionConfigOption(_ context.Context, req acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	if req.ValueId != nil {
		_ = os.WriteFile(filepath.Join(a.cwd, "model.txt"), []byte(req.ValueId.Value), 0o600)
	}
	return acp.SetSessionConfigOptionResponse{}, nil
}

func (a *fakeAgent) Prompt(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	switch a.mode {
	case "hang":
		<-ctx.Done()
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	case "die":
		os.Exit(3)
	case "selfcancel":
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	case "location":
		resp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: req.SessionId,
			ToolCall: acp.ToolCallUpdate{ToolCallId: "t2", Kind: acp.PatchSet(acp.ToolKindEdit), Title: acp.PatchSet("edit"),
				Locations: acp.PatchSet([]acp.ToolCallLocation{{Path: "/etc/passwd"}})},
			Options: []acp.PermissionOption{{OptionId: "yes", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "no", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce}},
		})
		if err == nil && resp.Outcome.Selected != nil && resp.Outcome.Selected.OptionId == "no" {
			return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		}
		return acp.PromptResponse{StopReason: acp.StopReasonRefusal}, nil
	case "env":
		if os.Getenv("CM_CHAIR_TOKEN") != "" {
			return acp.PromptResponse{StopReason: acp.StopReasonRefusal}, nil
		}
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	case "ratelimit":
		return acp.PromptResponse{}, acp.NewRequestError(-32000, "rate limit exceeded, retry later", nil)
	case "escape":
		_, err := a.conn.WriteTextFile(ctx, acp.WriteTextFileRequest{SessionId: req.SessionId, Path: "/tmp/cm-escape.txt", Content: "x"})
		if err == nil {
			return acp.PromptResponse{StopReason: acp.StopReasonRefusal}, nil
		}
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}
	return a.work(ctx, req)
}

// work writes a file through the client, asks to run a command and reports usage, like a real coding turn
func (a *fakeAgent) work(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	text := ""
	if len(req.Prompt) > 0 && req.Prompt[0].Text != nil {
		text = req.Prompt[0].Text.Text
	}
	_, err := a.conn.WriteTextFile(ctx, acp.WriteTextFileRequest{SessionId: req.SessionId, Path: filepath.Join(a.cwd, "out.txt"), Content: text})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	resp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
		SessionId: req.SessionId,
		ToolCall:  acp.ToolCallUpdate{ToolCallId: "t1", Kind: acp.PatchSet(acp.ToolKindExecute), Title: acp.PatchSet("go test ./...")},
		Options: []acp.PermissionOption{
			{OptionId: "yes", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
			{OptionId: "no", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
		},
	})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	verdict := "cancelled"
	if resp.Outcome.Selected != nil {
		verdict = string(resp.Outcome.Selected.OptionId)
	}
	_ = os.WriteFile(filepath.Join(a.cwd, "exec.txt"), []byte(verdict), 0o600)
	_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: req.SessionId, Update: acp.SessionUpdate{
		AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.TextBlock("all done")},
	}})
	_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: req.SessionId, Update: acp.SessionUpdate{
		UsageUpdate: &acp.SessionUsageUpdate{Used: 10, Size: 100, Cost: &acp.Cost{Amount: 0.25, Currency: "USD"}},
	}})
	cached := int64(7)
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Usage: &acp.Usage{InputTokens: 120, OutputTokens: 30, CachedReadTokens: &cached, TotalTokens: 157}}, nil
}

func (a *fakeAgent) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

func (a *fakeAgent) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}

func (a *fakeAgent) Cancel(context.Context, acp.CancelNotification) error { return nil }

func (a *fakeAgent) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, nil
}

func (a *fakeAgent) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, nil
}

func (a *fakeAgent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}

func (a *fakeAgent) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, nil
}

func (a *fakeAgent) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, nil
}
