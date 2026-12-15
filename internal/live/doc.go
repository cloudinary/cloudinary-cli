// Package live holds the opt-in live pass: tests that drive the real command path against a
// real Cloudinary product environment.
//
// It has no code of its own, only tests, and they are skipped unless CLD_LIVE=1. Run it with
//
//	CLD_LIVE=1 go test ./internal/live/... -count=1 -v
//
// with CLOUDINARY_URL set for a cloud you can upload to and delete from. Everything the pass
// creates lives under a random prefix, cld-live-<8 hex>, and is deleted before the test ends.
package live
