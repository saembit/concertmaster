package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chair.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func chairCommandFor(t *testing.T) (*cobra.Command, *chairFlags) {
	t.Helper()
	c := &chairFlags{}
	cmd := &cobra.Command{Use: "chair"}
	addChairFlags(cmd, c)
	configFlag(cmd, &c.configPath, chairConfigFile)
	return cmd, c
}

func TestConfigFillsUnsetFlags(t *testing.T) {
	path := writeConfig(t, "slots: 6\nlabels: [gpu, linux]\nagents:\n  codex: {mode: cli, cli_binary: /opt/codex}\n")
	cmd, c := chairCommandFor(t)
	if err := cmd.ParseFlags([]string{"--config", path}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadAndApply(cmd, c.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if c.slots != 6 || len(c.labels) != 2 || c.labels[0] != "gpu" {
		t.Fatalf("slots %d labels %v", c.slots, c.labels)
	}
	if cfg.agents["codex"].Mode != "cli" || cfg.agents["codex"].CLIBinary != "/opt/codex" {
		t.Fatalf("agents %+v", cfg.agents)
	}
}

func TestConfigReadsOpenAIBlock(t *testing.T) {
	path := writeConfig(t, "openai:\n  base_url: http://gpu-a:8000/v1\n  api_key_env: VLLM_KEY\n  model: gpt-oss-120b\n")
	cmd, c := chairCommandFor(t)
	if err := cmd.ParseFlags([]string{"--config", path}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadAndApply(cmd, c.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.openai == nil || cfg.openai.BaseURL != "http://gpu-a:8000/v1" || cfg.openai.Model != "gpt-oss-120b" {
		t.Fatalf("openai %+v", cfg.openai)
	}
}

func TestFlagsAndEnvBeatConfig(t *testing.T) {
	path := writeConfig(t, "slots: 6\nwork-root: /from/file\n")
	t.Setenv("CM_WORK_ROOT", "/from/env")
	cmd, c := chairCommandFor(t)
	if err := cmd.ParseFlags([]string{"--config", path, "--slots", "3"}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAndApply(cmd, c.configPath); err != nil {
		t.Fatal(err)
	}
	if c.slots != 3 || c.workRoot != "/from/env" {
		t.Fatalf("slots %d work root %s", c.slots, c.workRoot)
	}
}

func TestConfigRejectsUnknownSettings(t *testing.T) {
	cases := map[string]string{
		"unknown flag":       "slotz: 3\n",
		"unknown agent":      "agents:\n  codex: {moed: cli}\n",
		"unknown openai key": "openai:\n  base_url: http://x\n  max_tokens: 9\n",
		"bad value":          "slots: lots\n",
	}
	for name, body := range cases {
		cmd, c := chairCommandFor(t)
		if err := cmd.ParseFlags([]string{"--config", writeConfig(t, body)}); err != nil {
			t.Fatal(err)
		}
		if _, err := loadAndApply(cmd, c.configPath); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestMissingDefaultConfigIsFine(t *testing.T) {
	cmd, c := chairCommandFor(t)
	c.configPath = filepath.Join(t.TempDir(), "absent.yaml")
	if _, err := loadAndApply(cmd, c.configPath); err != nil {
		t.Fatalf("missing default config: %v", err)
	}
	if err := cmd.ParseFlags([]string{"--config", c.configPath}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAndApply(cmd, c.configPath); err == nil {
		t.Fatal("a missing config named explicitly must fail")
	}
}

func TestParseWindow(t *testing.T) {
	cases := map[string]time.Duration{"7d": 7 * 24 * time.Hour, "36h": 36 * time.Hour, "90m": 90 * time.Minute}
	for text, want := range cases {
		if got, err := parseWindow(text); err != nil || got != want {
			t.Errorf("%s: %s %v", text, got, err)
		}
	}
	for _, bad := range []string{"0d", "-1h", "xd", "soon", "", "500ms", "367d", "200000000d", "9000h"} {
		if _, err := parseWindow(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if shortDuration(0) != "-" || shortDuration(42) != "42ms" || shortDuration(1530) != "1.5s" {
		t.Fatal("durations print wrong")
	}
}

func TestNotifyBlock(t *testing.T) {
	path := writeConfig(t, "notify:\n  - name: discord\n    discord: {url: \"https://discord.com/api/webhooks/1/abc\"}\n    digest_at: \"09:00\"\n")
	cfg, err := loadConfig(path, true)
	if err != nil || len(cfg.notify) != 1 || cfg.notify[0].Discord == nil || cfg.notify[0].DigestAt != "09:00" {
		t.Fatalf("notify %+v err %v", cfg.notify, err)
	}
	typo := writeConfig(t, "notify:\n  - name: x\n    webhok: {url: \"https://x\"}\n")
	if _, err := loadConfig(typo, true); err == nil {
		t.Fatal("misspelled key accepted")
	}
}
