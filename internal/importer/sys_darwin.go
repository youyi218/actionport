package importer

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// noCache keeps f's data out of the system's file cache, so that reading a
// copy back reads the disk rather than memory, and a big import does not push
// everything else out of the cache. Best effort.
func noCache(f *os.File) {
	_, _, _ = syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_NOCACHE, 1)
}

// FreeSpace returns the bytes free for files in dir, which need not exist yet.
func FreeSpace(dir string) (int64, error) {
	st, err := statfs(dir)
	if err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// sameVolume tells whether a and b are on one mounted volume.
func sameVolume(a, b string) bool {
	x, errA := statfs(a)
	y, errB := statfs(b)
	return errA == nil && errB == nil && x.Mntonname == y.Mntonname
}

// statfs describes the volume of path, or of its closest existing parent.
func statfs(path string) (syscall.Statfs_t, error) {
	var st syscall.Statfs_t
	for {
		err := syscall.Statfs(path, &st)
		if err == nil || !errors.Is(err, os.ErrNotExist) || filepath.Dir(path) == path {
			return st, err
		}
		path = filepath.Dir(path)
	}
}
