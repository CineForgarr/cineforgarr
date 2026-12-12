//go:build !darwin

package virtualimport

import "syscall"

// This reviewer currently supports continuity proof only on the Darwin
// backing filesystem, not inside the guest whose inode mapping changed.
func legacyBirth(_ *syscall.Stat_t) (int64, int64) { return 0, 0 }
