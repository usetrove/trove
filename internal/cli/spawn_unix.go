//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"syscall"
)

// spawnDetached starts `trove <args>` in its own session with no standard streams, and does not wait for it: the
// hook that starts it returns at once, and Claude Code, which waits for the hook's output to close, is never held up
// by it. Used by the Stop hook for the press-Enter suggestion waiter.
func spawnDetached(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...) //nolint:gosec // our own binary, fixed subcommand
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
