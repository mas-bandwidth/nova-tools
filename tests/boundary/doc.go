// Package boundary holds the layout tests of nova-tools: the allowed top-level
// shape, the no-library rule and the dependency list. It has no code of its
// own; see AGENTS.md.
//
// It is a package below the root so that the root stays free of Go files and
// `go build ./...` and `go vet ./...` see nothing new at the top level.
package boundary
