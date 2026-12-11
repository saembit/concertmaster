// Package buildinfo carries version data stamped in at link time with -ldflags -X.
package buildinfo

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

// Set with -ldflags "-X github.com/saembit/concertmaster/internal/buildinfo.Version=..."
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
	Flavor  = "pure"
)

// String renders one line of build information
func String() string {
	commit := Commit
	if commit == "" {
		commit = vcsRevision()
	}
	return fmt.Sprintf("cm %s (commit %s, built %s, %s, flavor %s, %s/%s)",
		Version, orUnknown(commit), orUnknown(Date), runtime.Version(), Flavor, runtime.GOOS, runtime.GOARCH)
}

func vcsRevision() string {
	info, isAvailable := debug.ReadBuildInfo()
	if !isAvailable {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" && len(setting.Value) >= 12 {
			return setting.Value[:12]
		}
	}
	return ""
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
