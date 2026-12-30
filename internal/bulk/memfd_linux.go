package bulk

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Map accepts only immutable, bounded shmem. Check seals before size so
// another descriptor cannot race validation by truncating the mapping.
func Map(fd int) ([]byte, error) {
	const required = unix.F_SEAL_WRITE | unix.F_SEAL_SHRINK | unix.F_SEAL_GROW
	seals, err := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0)
	if err != nil || seals&required != required {
		return nil, errors.New("expected sealed memfd")
	}
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if fs.Type != unix.TMPFS_MAGIC || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 0 || st.Size <= 0 || st.Size > Max {
		return nil, errors.New("invalid shared block")
	}
	return unix.Mmap(fd, 0, int(st.Size), unix.PROT_READ, unix.MAP_SHARED)
}
