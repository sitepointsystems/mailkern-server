// Package version says which build is running, from what the Go toolchain records in the binary.
package version

import "runtime/debug"

// String returns the module version, followed by the VCS revision (12 characters) when the build recorded
// one, and "+dirty" for a build from a modified tree, for example "(devel) 0f8c243a1b2c+dirty".
func String() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	return describe(info)
}

func describe(info *debug.BuildInfo) string {
	v := info.Main.Version
	if v == "" {
		v = "(devel)"
	}
	var revision string
	modified := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if revision == "" {
		return v
	}
	if len(revision) > 12 {
		revision = revision[:12]
	}
	if modified {
		revision += "+dirty"
	}
	return v + " " + revision
}
