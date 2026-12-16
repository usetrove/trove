//go:build windows

package cli

// spawnDetached is not available on Windows, which has no desktop dialog channel for suggestions; the Stop hook
// then uses the terminal line only.
var spawnDetached func(args []string) error
