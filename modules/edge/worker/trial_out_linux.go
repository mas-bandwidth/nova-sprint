//go:build linux

package worker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The outputs a trial user's wall may leave: each file at most
// trialOutMaxFile, at most trialOutMaxFiles entries.
const (
	trialOutMaxFile  = 64 << 20
	trialOutMaxFiles = 100000
)

// freeBytes_internal is the space free to the login on path's file system.
func freeBytes_internal(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// openBeneath_internal opens name under dirfd with openat2: no symbolic
// link anywhere in it (RESOLVE_NO_SYMLINKS) and nothing outside dirfd
// (RESOLVE_BENEATH), not following a final link, not blocking on a FIFO.
func openBeneath_internal(dirfd int, name string, flags int) (int, error) {
	return unix.Openat2(dirfd, name, &unix.OpenHow{
		Flags:   uint64(flags | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC),
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH,
	})
}

// copyTrialOutTree_internal copies the named outputs of out (the trial's
// <root>/out/slotK) into dst, every directory and file opened beneath out
// by openat2 (openBeneath_internal) and checked on its own descriptor: a
// directory or a regular file owned by uid, a file within
// trialOutMaxFile, at most trialOutMaxFiles in all; anything else (a link,
// a FIFO, a device, another owner's) is left. Run after the trial user's
// processes are killed (nova-trial-reset --kill-only), so nothing swaps a
// path as it is read; the openat2 holds even if one did.
func copyTrialOutTree_internal(out, dst string, uid int, names []string) error {
	root, err := unix.Open(out, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open the trial's output %s: %w", out, err)
	}
	defer func() { _ = unix.Close(root) }() // the worker's own descriptor
	count := 0
	var walk func(dirfd int, rel string) error
	walk = func(dirfd int, rel string) error {
		var st unix.Stat_t
		if err := unix.Fstat(dirfd, &st); err != nil || int(st.Uid) != uid || st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return nil
		}
		if err := os.MkdirAll(filepath.Join(dst, rel), 0o700); err != nil {
			return err
		}
		names, err := readDirNames_internal(dirfd)
		if err != nil {
			return nil
		}
		for _, n := range names {
			if count >= trialOutMaxFiles {
				return fmt.Errorf("the trial's output holds more than %d entries", trialOutMaxFiles)
			}
			count++
			if fd, err := openBeneath_internal(dirfd, n, unix.O_RDONLY|unix.O_DIRECTORY); err == nil {
				err = walk(fd, filepath.Join(rel, n))
				_ = unix.Close(fd) // the worker's own descriptor
				if err != nil {
					return err
				}
				continue
			}
			if err := copyBeneath_internal(dirfd, n, filepath.Join(dst, rel, n), uid); err != nil {
				return err
			}
		}
		return nil
	}
	var errs []error
	for _, name := range names {
		if !filepath.IsLocal(name) {
			continue
		}
		if fd, err := openBeneath_internal(root, name, unix.O_RDONLY|unix.O_DIRECTORY); err == nil {
			errs = append(errs, walk(fd, name))
			_ = unix.Close(fd) // the worker's own descriptor
		} else {
			errs = append(errs, copyBeneath_internal(root, name, filepath.Join(dst, name), uid))
		}
	}
	return errors.Join(errs...)
}

// copyBeneath_internal copies name under dirfd to to: a regular file owned
// by uid within trialOutMaxFile, checked on its descriptor; else nothing.
func copyBeneath_internal(dirfd int, name, to string, uid int) error {
	fd, err := openBeneath_internal(dirfd, name, unix.O_RDONLY)
	if err != nil {
		return nil // a link, a vanished name: not taken
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }() // read only
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || int(st.Uid) != uid || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil
	}
	if st.Size > trialOutMaxFile {
		return fmt.Errorf("the trial's output %s is %d bytes, over %d", name, st.Size, trialOutMaxFile)
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(st.Mode&0o755)|0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(f, trialOutMaxFile))
	return errors.Join(err, out.Close())
}

// readDirNames_internal is the names in the directory at dirfd.
func readDirNames_internal(dirfd int) ([]string, error) {
	fd, err := unix.Dup(dirfd)
	if err != nil {
		return nil, err
	}
	d := os.NewFile(uintptr(fd), "dir")
	defer func() { _ = d.Close() }() // read only
	return d.Readdirnames(-1)
}
