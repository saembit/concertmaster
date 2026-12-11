//go:build unix

package instrument

import (
	"fmt"
	"os/exec"
	"sort"
)

// Agent instrument names
const (
	ClaudeCodeName = "claude-code"
	CodexName      = "codex"
)

// Agent modes
const (
	ModeAuto = "auto"
	ModeACP  = "acp"
	ModeCLI  = "cli"
	ModeOff  = "off"
)

// AgentConfig says how a chair runs one agent instrument
type AgentConfig struct {
	// Mode is auto (ACP when its adapter is installed, else the CLI), acp, cli or off
	Mode string `yaml:"mode"`
	// ACPCommand overrides the adapter command, like [npx, -y, @zed-industries/claude-code-acp]
	ACPCommand []string `yaml:"acp_command"`
	// CLIBinary overrides the headless CLI binary
	CLIBinary string `yaml:"cli_binary"`
}

type agentDefaults struct {
	acpCandidates [][]string
	// modelEnv picks the model when the ACP adapter has no model option
	modelEnv  string
	cliBinary string
	args      func(binary string) func(RunRequest) []string
	parser    func() streamParser
}

var knownAgents = map[string]agentDefaults{
	ClaudeCodeName: {
		acpCandidates: [][]string{{"claude-agent-acp"}, {"claude-code-acp"}},
		modelEnv:      "ANTHROPIC_MODEL",
		cliBinary:     "claude", args: ClaudeArgs, parser: NewClaudeParser,
	},
	CodexName: {
		acpCandidates: [][]string{{"codex-acp"}},
		cliBinary:     "codex", args: CodexArgs, parser: NewCodexParser,
	},
}

// AgentChoice is what a chair picked for one agent, for logs
type AgentChoice struct {
	Name    string
	Mode    string
	Command []string
}

// LookPath finds binaries; tests replace it
type LookPath func(file string) (string, error)

// Agents builds the agent instruments this machine can run. configs may be nil; an agent with no
// config runs in auto mode, and one whose binaries are missing is left out rather than failing later
func Agents(configs map[string]AgentConfig, lookPath LookPath) ([]Instrument, []AgentChoice, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	for name := range configs {
		if _, isKnown := knownAgents[name]; !isKnown {
			return nil, nil, fmt.Errorf("unknown agent %q; known agents are claude-code and codex", name)
		}
	}
	names := make([]string, 0, len(knownAgents))
	for name := range knownAgents {
		names = append(names, name)
	}
	sort.Strings(names)
	var (
		instruments []Instrument
		choices     []AgentChoice
	)
	for _, name := range names {
		inst, choice, err := buildAgent(name, configs[name], lookPath)
		if err != nil {
			return nil, nil, err
		}
		choices = append(choices, choice)
		if inst != nil {
			instruments = append(instruments, inst)
		}
	}
	return instruments, choices, nil
}

func buildAgent(name string, cfg AgentConfig, lookPath LookPath) (Instrument, AgentChoice, error) {
	defaults := knownAgents[name]
	mode := cfg.Mode
	if mode == "" {
		mode = ModeAuto
	}
	if mode != ModeAuto && mode != ModeACP && mode != ModeCLI && mode != ModeOff {
		return nil, AgentChoice{}, fmt.Errorf("agent %s: mode %q must be auto, acp, cli or off", name, mode)
	}
	off := AgentChoice{Name: name, Mode: ModeOff}
	if mode == ModeOff {
		return nil, off, nil
	}
	if mode == ModeAuto || mode == ModeACP {
		if command, isFound := findACP(cfg, defaults, lookPath); isFound {
			return ACP{InstrumentName: name, Command: command, ModelEnv: defaults.modelEnv}, AgentChoice{Name: name, Mode: ModeACP, Command: command}, nil
		}
		if mode == ModeACP {
			return nil, AgentChoice{}, fmt.Errorf("agent %s: mode acp but no ACP adapter found on PATH", name)
		}
	}
	binary := cfg.CLIBinary
	if binary == "" {
		binary = defaults.cliBinary
	}
	path, err := lookPath(binary)
	if err != nil {
		if mode == ModeCLI {
			return nil, AgentChoice{}, fmt.Errorf("agent %s: mode cli but %s not found: %w", name, binary, err)
		}
		return nil, off, nil
	}
	inst := CLIAgent{InstrumentName: name, Args: defaults.args(path), NewParser: defaults.parser}
	return inst, AgentChoice{Name: name, Mode: ModeCLI, Command: []string{path}}, nil
}

// findACP returns the configured adapter command, or the first default adapter on PATH
func findACP(cfg AgentConfig, defaults agentDefaults, lookPath LookPath) ([]string, bool) {
	candidates := defaults.acpCandidates
	if len(cfg.ACPCommand) > 0 {
		candidates = [][]string{cfg.ACPCommand}
	}
	for _, candidate := range candidates {
		path, err := lookPath(candidate[0])
		if err != nil {
			continue
		}
		return append([]string{path}, candidate[1:]...), true
	}
	return nil, false
}
