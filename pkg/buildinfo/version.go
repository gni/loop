// Package buildinfo identifies the source used for a CLI build.
package buildinfo

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

// Release builds set these values with -ldflags -X.
var Version = "dev"
var Commit = "unknown"

func init() {
	if Version != "dev" {
		return
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		Version = info.Main.Version
	}
}

func String() string {
	commit := Commit
	dirty := false
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && commit == "unknown" {
				commit = setting.Value
			}
			if setting.Key == "vcs.modified" {
				dirty = setting.Value == "true"
			}
		}
	}
	if len(commit) > 12 {
		commit = commit[:12]
	}
	if dirty {
		commit += "+modified"
	}
	if commit == "unknown" {
		return fmt.Sprintf("%s (%s/%s; %s)", Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
	}
	return fmt.Sprintf("%s (%s; %s/%s; %s)", Version, commit, runtime.GOOS, runtime.GOARCH, runtime.Version())
}
