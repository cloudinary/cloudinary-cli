// Package version holds the build metadata of the cld binary.
//
// The values are injected at build time with
//
//	-ldflags "-X github.com/cloudinary/cloudinary-cli/v2/internal/version.Version=..."
//
// (see the Makefile) and default to "dev" otherwise. They must stay plain
// string variables: -X cannot set constants or computed values.
package version

// Version is the release version of the binary.
var Version = "dev"

// Commit is the source commit the binary was built from.
var Commit = "dev"

// Date is the build date of the binary.
var Date = "dev"
