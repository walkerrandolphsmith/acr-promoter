// Package version reports the build version, set at link time with
// -ldflags "-X github.com/walkerrandolphsmith/acr-promoter/internal/version.Version=v1.2.3".
package version

import "runtime/debug"

// Version is the release version. It is "dev" for local builds.
var Version = "dev"

// Commit is the source commit, when known.
var Commit = ""

// String returns the version and commit.
func String() string {
	commit := Commit
	if commit == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, s := range info.Settings {
				if s.Key == "vcs.revision" && len(s.Value) >= 12 {
					commit = s.Value[:12]
				}
			}
		}
	}
	if commit == "" {
		return Version
	}
	return Version + " (" + commit + ")"
}
