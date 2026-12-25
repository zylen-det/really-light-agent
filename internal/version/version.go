package version

import "runtime/debug"

// Version is injected at build time via -ldflags "-X really-light-agent/internal/version.Version=...".
// When unset, Get falls back to module build info if available, otherwise "dev".
var Version = "dev"

// Get returns the active build version string.
func Get() string {
	if Version != "" && Version != "dev" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	if Version != "" {
		return Version
	}
	return "dev"
}
