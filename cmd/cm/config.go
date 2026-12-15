package main

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/saembit/concertmaster/internal/instrument"
	"github.com/saembit/concertmaster/internal/notify"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.yaml.in/yaml/v3"
)

// Config files hold the same settings as flags, keyed by flag name, plus an agents block for chairs.
// Precedence is flag, then CM_ environment variable, then file, then the built in default

// envInUsage finds the environment variable a flag's help text names, like "(CM_LISTEN)"
var envInUsage = regexp.MustCompile(`\((CM_[A-Z_]+)\)`)

// fileConfig is one parsed config file
type fileConfig struct {
	path     string
	settings map[string]any
	agents   map[string]instrument.AgentConfig
	notify   []notify.Target
	openai   *instrument.OpenAIConfig
}

// configFlag adds --config to cmd; the default file is used only when it exists
func configFlag(cmd *cobra.Command, target *string, defaultName string) {
	cmd.Flags().StringVar(target, "config", envOr("CM_CONFIG", defaultConfigPath(defaultName)),
		"YAML config file keyed by flag name (CM_CONFIG)")
}

func defaultConfigPath(name string) string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "cm", name)
}

// loadConfig reads path. A missing file is fine when isExplicit is false, so default paths are optional
func loadConfig(path string, isExplicit bool) (fileConfig, error) {
	cfg := fileConfig{path: path, settings: map[string]any{}}
	if path == "" {
		return cfg, nil
	}
	// #nosec G304 -- the operator names their own config file
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !isExplicit {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("read config: %w", err)
	}
	var doc map[string]yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return cfg, fmt.Errorf("config %s: %w", path, err)
	}
	for key, node := range doc {
		if key == "agents" || key == "notify" || key == "openai" {
			if err := decodeBlock(key, node, &cfg); err != nil {
				return cfg, err
			}
			continue
		}
		var value any
		if err := node.Decode(&value); err != nil {
			return cfg, fmt.Errorf("config %s: %s: %w", path, key, err)
		}
		cfg.settings[key] = value
	}
	return cfg, nil
}

// decodeBlock reads the agents, notify or openai block strictly, so a typo in a key is an error
func decodeBlock(key string, node yaml.Node, cfg *fileConfig) error {
	var raw bytes.Buffer
	encoder := yaml.NewEncoder(&raw)
	if err := encoder.Encode(&node); err != nil {
		return fmt.Errorf("config %s: %s: %w", cfg.path, key, err)
	}
	decoder := yaml.NewDecoder(&raw)
	decoder.KnownFields(true)
	var target any = &cfg.agents
	switch key {
	case "notify":
		target = &cfg.notify
	case "openai":
		target = &cfg.openai
	}
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("config %s: %s: %w", cfg.path, key, err)
	}
	return nil
}

// apply sets every flag the file names unless the flag was given or its environment variable is set
func (cfg fileConfig) apply(flags *pflag.FlagSet) error {
	keys := make([]string, 0, len(cfg.settings))
	for key := range cfg.settings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		flag := flags.Lookup(key)
		if flag == nil || key == "config" {
			return fmt.Errorf("config %s: unknown setting %q", cfg.path, key)
		}
		if flag.Changed || isEnvSet(flag) {
			continue
		}
		if err := flags.Set(key, settingString(cfg.settings[key])); err != nil {
			return fmt.Errorf("config %s: %s: %w", cfg.path, key, err)
		}
	}
	return nil
}

func isEnvSet(flag *pflag.Flag) bool {
	match := envInUsage.FindStringSubmatch(flag.Usage)
	return match != nil && os.Getenv(match[1]) != ""
}

// settingString turns a YAML value into flag text; lists become comma separated
func settingString(value any) string {
	list, isList := value.([]any)
	if !isList {
		return fmt.Sprint(value)
	}
	parts := make([]string, 0, len(list))
	for _, item := range list {
		parts = append(parts, fmt.Sprint(item))
	}
	return strings.Join(parts, ",")
}

// warnIfShared flags config files other users can read, since they may hold tokens
func (cfg fileConfig) warnIfShared(log *slog.Logger) {
	if cfg.path == "" {
		return
	}
	info, err := os.Stat(cfg.path)
	if err != nil {
		return
	}
	if info.Mode().Perm()&0o077 != 0 {
		log.Warn("config file is readable by other users; tokens in it are exposed", "path", cfg.path, "mode", info.Mode().Perm().String())
	}
}

// loadAndApply is the PreRunE body: read the file, then fill unset flags from it
func loadAndApply(cmd *cobra.Command, path string) (fileConfig, error) {
	cfg, err := loadConfig(path, cmd.Flags().Changed("config") || os.Getenv("CM_CONFIG") != "")
	if err != nil {
		return cfg, err
	}
	return cfg, cfg.apply(cmd.Flags())
}
