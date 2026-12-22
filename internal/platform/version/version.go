package version

// Set at build time: -ldflags "-X .../internal/platform/version.Version=0.0.1 -X ...Commit=abc".
var (
	Version   = "0.0.1"
	Commit    = "none"
	BuildDate = "unknown"
)
