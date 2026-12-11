// Package logging builds the process logger: text on a terminal, JSON otherwise.
package logging

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// New returns a logger at level ("debug", "info", "warn", "error"), JSON when isJSON is set
func New(level string, isJSON bool) (*slog.Logger, error) {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(strings.ToUpper(level))); err != nil {
		return nil, fmt.Errorf("log level %q: use debug, info, warn or error", level)
	}
	opts := &slog.HandlerOptions{Level: lvl}
	if isJSON {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts)), nil
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts)), nil
}
