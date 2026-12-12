package virtualimport

import "syscall"

func legacyBirth(st *syscall.Stat_t) (int64, int64) {
	return st.Birthtimespec.Sec, st.Birthtimespec.Nsec
}
