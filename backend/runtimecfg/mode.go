// Package runtimecfg defines startup-only capabilities, independent of DB settings.
package runtimecfg

import (
	"runtime/debug"
)

// buildRevision is injected only by a validated clean CI Docker build.
var buildRevision string

// publicSourceRevision is explicitly opted into by the release build.
var publicSourceRevision string

// PublicSourceRevision returns the exact public source commit when the build opts in.
// A VCS-derived build ID cannot enable publication.
func PublicSourceRevision() string {
	if publicSourceRevision != buildRevision || !validRevision(publicSourceRevision) {
		return ""
	}
	return publicSourceRevision
}

func validRevision(value string) bool {
	// Git reserves the all-zero OID as absence, never a source identity.
	if len(value) != 40 || value == "0000000000000000000000000000000000000000" {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// buildIDFromVCS admits a source identity only when both the exact revision
// and the dirty-state bit are explicitly available and unambiguous.
func buildIDFromVCS(settings []debug.BuildSetting) string {
	var revision string
	var seenRevision, seenModified, dirty bool
	for _, setting := range settings {
		switch setting.Key {
		case "vcs.revision":
			if seenRevision || !validRevision(setting.Value) {
				return "unknown"
			}
			seenRevision = true
			revision = setting.Value
		case "vcs.modified":
			if seenModified || (setting.Value != "true" && setting.Value != "false") {
				return "unknown"
			}
			seenModified = true
			dirty = setting.Value == "true"
		}
	}
	if !seenRevision || !seenModified {
		return "unknown"
	}
	if dirty {
		return revision + "-dirty"
	}
	return revision
}

func BuildID() string {
	if buildRevision != "" {
		if validRevision(buildRevision) {
			return buildRevision
		}
		// Invalid build-time injection is an error in the build, not a reason
		// to silently substitute an unrelated VCS revision.
		return "unknown"
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	return buildIDFromVCS(info.Settings)
}
