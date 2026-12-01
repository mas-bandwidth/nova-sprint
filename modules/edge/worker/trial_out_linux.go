//go:build linux

package worker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// The outputs a trial user's wall may leave: each file at most
// trialOutMaxFile, at most trialOutMaxFiles entries.
const (
	trialOutMaxFile  = 64 << 20
	trialOutMaxFiles = 100000
	trialOutChunk    = 1024
	trialOutMaxTotal = 4 << 30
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
// trialOutMaxFile, all of them within trialOutMaxTotal; a link owned by uid inside the output's PATHS
// (keep[name]; nil: the whole output) is recorded as a link, its target
// read with readlinkat and never followed; anything else (a FIFO, a
// device, another owner's, a link outside PATHS) is left, and nothing
// outside PATHS is read at all (a directory that holds none of them is not
// opened). Every directory is read in chunks, the trialOutMaxFiles entries
// counted as they are read. A cap passed is errTrialOutCap. Run after the
// trial user's processes are killed (nova-trial-reset --kill), so
// nothing swaps a path as it is read; the openat2 holds even if one did.
func copyTrialOutTree_internal(out, dst string, uid int, names []string, keep map[string][]string) error {
	return copyTrialOutCapped_internal(out, dst, uid, names, keep, trialOutMaxFiles, trialOutMaxTotal)
}

// copyTrialOutCapped_internal is copyTrialOutTree_internal with its entry
// cap maxFiles and its bytes cap maxTotal.
func copyTrialOutCapped_internal(out, dst string, uid int, names []string, keep map[string][]string, maxFiles int, maxTotal int64) error {
	root, err := unix.Open(out, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open the trial's output %s: %w", out, err)
	}
	defer func() { _ = unix.Close(root) }() // the worker's own descriptor
	count, total := 0, int64(0)
	var walk func(dirfd int, name, rel string) error
	copyEntry := func(dirfd int, n, name, rel string) error {
		paths := keep[name]
		var st unix.Stat_t
		if err := unix.Fstatat(dirfd, n, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return unreadOut_internal(rel, err) // gone: not taken; else the copy is incomplete
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFLNK:
			if int(st.Uid) != uid || paths == nil || !trialPathsKeep_internal(paths, rel, false) {
				return nil
			}
			buf := make([]byte, 4096)
			k, err := unix.Readlinkat(dirfd, n, buf)
			if err != nil {
				return unreadOut_internal(rel, err)
			}
			if k >= len(buf) {
				return fmt.Errorf("%w: the trial's output link %s is longer than %d bytes", errTrialOutCap, rel, len(buf)-1)
			}
			return os.Symlink(string(buf[:k]), filepath.Join(dst, name, rel))
		case unix.S_IFDIR:
			if paths != nil && !trialPathsKeep_internal(paths, rel, true) {
				return nil
			}
			fd, err := openBeneath_internal(dirfd, n, unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				return unreadOut_internal(rel, err)
			}
			defer func() { _ = unix.Close(fd) }() // the worker's own descriptor
			return walk(fd, name, rel)
		}
		if paths != nil && !trialPathsKeep_internal(paths, rel, false) {
			return nil
		}
		return copyBeneath_internal(dirfd, n, rel, filepath.Join(dst, name, rel), uid, &total, maxTotal)
	}
	walk = func(dirfd int, name, rel string) error {
		var st unix.Stat_t
		if err := unix.Fstat(dirfd, &st); err != nil || int(st.Uid) != uid || st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return nil
		}
		if err := os.MkdirAll(filepath.Join(dst, name, rel), 0o700); err != nil {
			return err
		}
		fd, err := unix.Dup(dirfd)
		if err != nil {
			return err
		}
		d := os.NewFile(uintptr(fd), "dir")
		defer func() { _ = d.Close() }() // read only
		for {
			chunk, rerr := d.Readdirnames(trialOutChunk)
			for _, n := range chunk {
				if count++; count > maxFiles {
					return fmt.Errorf("%w: the trial's output holds more than %d entries", errTrialOutCap, maxFiles)
				}
				if err := copyEntry(dirfd, n, name, filepath.Join(rel, n)); err != nil {
					return err
				}
			}
			if errors.Is(rerr, io.EOF) || rerr == nil && len(chunk) == 0 {
				return nil
			}
			if rerr != nil { // a directory that stopped reading: its rest would read as deleted
				return unreadOut_internal(filepath.Join(name, rel), rerr)
			}
		}
	}
	var errs []error
	for _, name := range names {
		if !filepath.IsLocal(name) || strings.Contains(name, "/") {
			continue
		}
		fd, err := openBeneath_internal(root, name, unix.O_RDONLY|unix.O_DIRECTORY)
		if err != nil {
			errs = append(errs, copyBeneath_internal(root, name, name, filepath.Join(dst, name), uid, &total, maxTotal))
			continue
		}
		errs = append(errs, walk(fd, name, ""))
		_ = unix.Close(fd) // the worker's own descriptor
	}
	return errors.Join(errs...)
}

// copyBeneath_internal copies name under dirfd (rel in the outputs) to
// to: a regular file owned by uid within trialOutMaxFile, checked on its
// descriptor; else nothing.
func copyBeneath_internal(dirfd int, name, rel, to string, uid int, total *int64, maxTotal int64) error {
	fd, err := openBeneath_internal(dirfd, name, unix.O_RDONLY)
	if err != nil {
		return unreadOut_internal(rel, err) // a link, a vanished name: not taken
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }() // read only
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || int(st.Uid) != uid || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil
	}
	if st.Size > trialOutMaxFile {
		return fmt.Errorf("%w: the trial's output %s is %d bytes, over %d", errTrialOutCap, name, st.Size, trialOutMaxFile)
	}
	if *total += st.Size; *total > maxTotal {
		return fmt.Errorf("%w: the trial's outputs pass %d bytes in all", errTrialOutCap, maxTotal)
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(st.Mode&0o755)|0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(f, trialOutMaxFile+1))
	if err == nil && n > trialOutMaxFile {
		err = fmt.Errorf("%w: the trial's output %s grew past %d bytes", errTrialOutCap, name, trialOutMaxFile)
	}
	return errors.Join(err, out.Close())
}

// unreadOut_internal is an output entry rel that could not be read: nil
// for one that is gone (ENOENT) or a link (ELOOP: a link is never
// followed, and is recorded as one where PATHS keep it), not taken; else
// the copy is incomplete, so no file is ever taken as deleted for a read
// that failed (seventh review, finding 4). One the attempt made
// unreadable (EACCES) is its own, over a cap; any other is the worker's.
func unreadOut_internal(rel string, err error) error {
	switch {
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENXIO), errors.Is(err, unix.EOPNOTSUPP):
		return nil // gone, a link, or a socket: not taken, as any other non-regular file
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return fmt.Errorf("%w: the trial's output %s could not be read: %w", errTrialOutCap, rel, err)
	}
	return fmt.Errorf("the trial's output %s could not be read: %w", rel, err)
}
