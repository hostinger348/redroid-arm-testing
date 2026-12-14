// Package buildinfo exposes version data injected at build time.
package buildinfo

var (
	// Version is the release version.
	Version = "dev"
	// Commit is the source revision.
	Commit = "none"
	// BuildTime is the UTC build timestamp.
	BuildTime = "unknown"
)
