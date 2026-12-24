package app

import (
	"runtime"
	"runtime/debug"
)

// version comes from the git tag, such as v1.2.3, which Go records in the program
// when building it. Between tags it also names the commit.
func version() string {
	v := "(unknown version)"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		v = info.Main.Version
	}
	return "godrive " + v + " " + runtime.GOOS + "/" + runtime.GOARCH
}
