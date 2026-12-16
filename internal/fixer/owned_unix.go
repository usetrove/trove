//go:build !windows

package fixer

import (
	"os"
	"syscall"
)

// ownedByUser reports whether the user running Trove owns the path.
func ownedByUser(p string) bool {
	fi, err := os.Lstat(p)
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
