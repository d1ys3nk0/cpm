# Contributing to CPM

Use the Go version in `go.mod` on macOS with Xcode Command Line Tools for SQLite through cgo. Build with `go build ./cmd/cpm`. Run `task check` for formatting, module consistency, vet, race tests, static analysis, vulnerability checks and secret scanning. Run `task snapshot` with GoReleaser v2 to build both Mac archives.

Use temporary homes and synthetic data for tests. Never submit real rollouts, credentials, configuration, local paths or database copies. For history changes, cover both switch directions, continuation and projection offsets, excluded sessions, and interrupted recovery. Include a regression test with a bug fix.

Maintainers publish canonical `vMAJOR.MINOR.PATCH` tags from verified main. The release workflow checks the tagged revision, publishes both archives with SHA-256 checksums after testing the final archives on macOS, then verifies published downloads against the tested checksums on Linux.
