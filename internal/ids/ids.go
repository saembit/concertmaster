// Package ids mints prefixed, time ordered identifiers.
package ids

import (
	"strings"

	"github.com/google/uuid"
)

// Prefixes for each entity kind, so an id says what it points at
const (
	PerformancePrefix = "perf_"
	PartPrefix        = "part_"
	ChairPrefix       = "chair_"
	SessionPrefix     = "sess_"
)

// New returns prefix followed by a UUIDv7 without dashes, which sorts by creation time
func New(prefix string) string {
	id, err := uuid.NewV7()
	if err != nil {
		// NewV7 only fails when the system random source fails; fall back to v4 rather than panic
		id = uuid.New()
	}
	return prefix + strings.ReplaceAll(id.String(), "-", "")
}

// HasPrefix reports whether id was minted with prefix
func HasPrefix(id, prefix string) bool {
	return strings.HasPrefix(id, prefix) && len(id) > len(prefix)
}
