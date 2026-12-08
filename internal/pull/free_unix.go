//go:build darwin || linux || freebsd

package pull

import "syscall"

// diskFree is the space available to unprivileged users on dir's file system.
func diskFree(dir string) (int64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true
}
