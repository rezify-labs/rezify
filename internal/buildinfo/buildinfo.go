// Package buildinfo holds values the release build injects with -ldflags.
package buildinfo

// Set at link time; the defaults mark a local development build.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// String formats the build information for `rezify version` and logs.
func String() string {
	return Version + " (" + Commit + ", " + Date + ")"
}
