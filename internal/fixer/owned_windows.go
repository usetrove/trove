//go:build windows

package fixer

// ownedByUser is not used on Windows, where the local settings file stays in the starting folder.
func ownedByUser(string) bool { return true }
