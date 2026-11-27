//go:build linux

// Package fsutil provides Linux-specific path safety checks, same-filesystem
// verification, non-blocking exclusive flock locking, and atomic directory/file
// operations for ruyi-deck.
package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// LockFileName is the local advisory flock filename placed in managed root directories.
const LockFileName = ".ruyi-deck.lock"

// FileLock holds an open Linux non-blocking exclusive flock descriptor.
type FileLock struct {
	fd   int
	path string
}

// Path returns the filesystem path of the lock file.
func (l *FileLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Release unlocks and closes the underlying file descriptor while keeping the
// small lock file on disk.
func (l *FileLock) Release() error {
	if l == nil || l.fd < 0 {
		return nil
	}
	fd := l.fd
	l.fd = -1

	unlockErr := syscall.Flock(fd, syscall.LOCK_UN)
	closeErr := syscall.Close(fd)
	if unlockErr != nil && closeErr != nil {
		return fmt.Errorf("release lock %s: unlock: %w; close: %v", l.path, unlockErr, closeErr)
	}
	if unlockErr != nil {
		return fmt.Errorf("release lock %s: %w", l.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close lock %s: %w", l.path, closeErr)
	}
	return nil
}

// AcquireLock obtains a non-blocking exclusive flock on <dir>/.ruyi-deck.lock.
// It rejects symlinks along dir or at the lock file itself.
func AcquireLock(dir string) (*FileLock, error) {
	if err := CheckExistingDirNoSymlinks(dir); err != nil {
		return nil, fmt.Errorf("validate lock directory %s: %w", dir, err)
	}

	lockPath := filepath.Join(filepath.Clean(dir), LockFileName)
	fd, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("lock file %s must not be a symlink", lockPath)
		}
		return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}

	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("stat lock file %s: %w", lockPath, err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("lock file %s must be a regular file", lockPath)
	}

	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = syscall.Close(fd)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("operation lock %s is already held by another process", lockPath)
		}
		return nil, fmt.Errorf("acquire lock %s: %w", lockPath, err)
	}

	return &FileLock{fd: fd, path: lockPath}, nil
}

// CheckNoSymlinkDirs inspects every existing prefix component of path from "/".
// Existing components must be real directories (not symlinks or files).
// Missing trailing components are allowed.
func CheckNoSymlinkDirs(path string) error {
	clean, err := cleanAbsolute(path)
	if err != nil {
		return err
	}

	for _, prefix := range pathPrefixes(clean) {
		fi, err := os.Lstat(prefix)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return fmt.Errorf("inspect path component %s: %w", prefix, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path component %s must not be a symlink", prefix)
		}
		if !fi.IsDir() {
			return fmt.Errorf("path component %s must be a directory", prefix)
		}
	}
	return nil
}

// CheckExistingDirNoSymlinks verifies that path exists, is a real directory,
// and has no symlink components anywhere along its path.
func CheckExistingDirNoSymlinks(path string) error {
	clean, err := cleanAbsolute(path)
	if err != nil {
		return err
	}

	for _, prefix := range pathPrefixes(clean) {
		fi, err := os.Lstat(prefix)
		if err != nil {
			return fmt.Errorf("inspect directory %s: %w", prefix, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path component %s must not be a symlink", prefix)
		}
		if !fi.IsDir() {
			return fmt.Errorf("path component %s must be a directory", prefix)
		}
	}
	return nil
}

// CheckRegularNonEmptyFile verifies that path's parent directory has no symlink
// components and that path itself is a non-empty regular file (not a symlink).
func CheckRegularNonEmptyFile(path string) (os.FileInfo, error) {
	clean, err := cleanAbsolute(path)
	if err != nil {
		return nil, err
	}
	if err := CheckExistingDirNoSymlinks(filepath.Dir(clean)); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(clean)
	if err != nil {
		return nil, fmt.Errorf("inspect file %s: %w", clean, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("file %s must not be a symlink", clean)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("file %s must be a regular file", clean)
	}
	if fi.Size() <= 0 {
		return nil, fmt.Errorf("file %s must not be empty", clean)
	}
	return fi, nil
}

// EnsureDir creates missing trailing directories for path with perm after
// confirming all existing components are real directories with no symlinks.
func EnsureDir(path string, perm os.FileMode) error {
	clean, err := cleanAbsolute(path)
	if err != nil {
		return err
	}
	if err := CheckNoSymlinkDirs(clean); err != nil {
		return err
	}

	for _, prefix := range pathPrefixes(clean) {
		fi, err := os.Lstat(prefix)
		if err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("path component %s must not be a symlink", prefix)
			}
			if !fi.IsDir() {
				return fmt.Errorf("path component %s must be a directory", prefix)
			}
			continue
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("inspect directory %s: %w", prefix, err)
		}
		if mkErr := os.Mkdir(prefix, perm); mkErr != nil {
			if !errors.Is(mkErr, os.ErrExist) {
				return fmt.Errorf("create directory %s: %w", prefix, mkErr)
			}
			fi, lstatErr := os.Lstat(prefix)
			if lstatErr != nil {
				return fmt.Errorf("re-inspect directory %s: %w", prefix, lstatErr)
			}
			if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
				return fmt.Errorf("path component %s must be a real directory", prefix)
			}
		}
	}
	return nil
}

// CreateTempDir creates a 0700 temporary directory inside an existing real parent directory.
func CreateTempDir(parent, prefix string) (string, error) {
	if err := CheckExistingDirNoSymlinks(parent); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(filepath.Clean(parent), prefix)
	if err != nil {
		return "", fmt.Errorf("create temporary directory in %s: %w", parent, err)
	}
	return dir, nil
}

// NearestExistingDir returns the deepest existing real directory along path.
func NearestExistingDir(path string) (string, error) {
	clean, err := cleanAbsolute(path)
	if err != nil {
		return "", err
	}
	if err := CheckNoSymlinkDirs(clean); err != nil {
		return "", err
	}

	cur := clean
	for {
		fi, err := os.Lstat(cur)
		if err == nil {
			if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
				return "", fmt.Errorf("path component %s must be a real directory", cur)
			}
			return cur, nil
		}
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("inspect %s: %w", cur, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("no existing parent directory for %s", clean)
		}
		cur = parent
	}
}

// CheckSameFilesystem verifies that pathA and pathB (using their nearest existing
// real directories if not yet created) reside on the same Linux filesystem device.
func CheckSameFilesystem(pathA, pathB string) error {
	dirA, err := NearestExistingDir(pathA)
	if err != nil {
		return fmt.Errorf("check filesystem for %s: %w", pathA, err)
	}
	dirB, err := NearestExistingDir(pathB)
	if err != nil {
		return fmt.Errorf("check filesystem for %s: %w", pathB, err)
	}

	devA, err := deviceID(dirA)
	if err != nil {
		return err
	}
	devB, err := deviceID(dirB)
	if err != nil {
		return err
	}
	if devA != devB {
		return fmt.Errorf("%s (%s) and %s (%s) are on different filesystems; staging and release areas must share a filesystem", pathA, dirA, pathB, dirB)
	}
	return nil
}

// IsDirEmpty reports whether dir is an existing real directory containing no entries.
func IsDirEmpty(dir string) (bool, error) {
	if err := CheckExistingDirNoSymlinks(dir); err != nil {
		return false, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, fmt.Errorf("read directory %s: %w", dir, err)
	}
	return len(entries) == 0, nil
}

// RenameDirIfNotExists renames src to dst after verifying dst does not already
// exist and dst's parent directory has no symlink components.
func RenameDirIfNotExists(src, dst string) error {
	cleanSrc, err := cleanAbsolute(src)
	if err != nil {
		return err
	}
	cleanDst, err := cleanAbsolute(dst)
	if err != nil {
		return err
	}
	if err := CheckExistingDirNoSymlinks(filepath.Dir(cleanDst)); err != nil {
		return err
	}
	if _, err := os.Lstat(cleanDst); err == nil {
		return fmt.Errorf("destination %s already exists", cleanDst)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect destination %s: %w", cleanDst, err)
	}
	if err := os.Rename(cleanSrc, cleanDst); err != nil {
		return fmt.Errorf("rename %s to %s: %w", cleanSrc, cleanDst, err)
	}
	return nil
}

// WriteFileAtomic writes data to a temporary file in the same directory as path,
// sets perm, syncs, and atomically renames it into place.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	clean, err := cleanAbsolute(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(clean)
	if err := CheckExistingDirNoSymlinks(dir); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".ruyi-deck-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	success := false
	defer func() {
		if !success {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file %s: %w", tmpName, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, clean); err != nil {
		return fmt.Errorf("replace %s: %w", clean, err)
	}
	success = true
	return nil
}

// ReplaceSymlinkAtomic creates a temporary symlink inside a private temporary
// directory on the same filesystem as dir, atomically renames it to dir/linkName,
// and cleans up the temporary directory. If replacement fails, any existing link
// is left untouched. If post-replace temp directory cleanup fails, an error is
// returned without undoing the link update.
func ReplaceSymlinkAtomic(dir, linkName, target string) error {
	if err := CheckExistingDirNoSymlinks(dir); err != nil {
		return err
	}
	if linkName == "" || strings.Contains(linkName, "/") || linkName == "." || linkName == ".." {
		return fmt.Errorf("invalid symlink name %q", linkName)
	}

	tmpDir, err := os.MkdirTemp(filepath.Clean(dir), ".ruyi-deck-link-*")
	if err != nil {
		return fmt.Errorf("create temp link directory in %s: %w", dir, err)
	}

	tmpLink := filepath.Join(tmpDir, linkName)
	if err := os.Symlink(target, tmpLink); err != nil {
		_ = RemoveTempDir(tmpDir)
		return fmt.Errorf("create temporary symlink %s -> %s: %w", tmpLink, target, err)
	}

	dstLink := filepath.Join(filepath.Clean(dir), linkName)
	if err := os.Rename(tmpLink, dstLink); err != nil {
		_ = RemoveTempDir(tmpDir)
		return fmt.Errorf("replace symlink %s -> %s: %w", dstLink, target, err)
	}

	if err := os.Remove(tmpDir); err != nil {
		return fmt.Errorf("clean up temporary symlink directory %s: %w", tmpDir, err)
	}
	return nil
}

// RemoveDirSafe recursively removes a verified direct real subdirectory of
// parentDir without following symlinks inside the directory tree.
func RemoveDirSafe(parentDir, childName string) error {
	if childName == "" || strings.Contains(childName, "/") || childName == "." || childName == ".." {
		return fmt.Errorf("invalid child directory name %q", childName)
	}
	if err := CheckExistingDirNoSymlinks(parentDir); err != nil {
		return err
	}
	target := filepath.Join(filepath.Clean(parentDir), childName)
	fi, err := os.Lstat(target)
	if err != nil {
		return fmt.Errorf("inspect directory %s: %w", target, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("refusing to remove non-directory or symlink %s", target)
	}
	return removeTreeNoFollow(target)
}

// RemoveTempDir recursively removes a temporary directory without following
// symlinks. It returns nil if path does not exist.
func RemoveTempDir(path string) error {
	clean, err := cleanAbsolute(path)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("inspect temporary directory %s: %w", clean, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("temporary path %s is not a real directory", clean)
	}
	return removeTreeNoFollow(clean)
}

func removeTreeNoFollow(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		child := filepath.Join(dir, entry.Name())
		fi, err := os.Lstat(child)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("inspect %s: %w", child, err)
		}
		if fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() {
			if err := removeTreeNoFollow(child); err != nil {
				return err
			}
			continue
		}
		if err := os.Remove(child); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", child, err)
		}
	}
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove directory %s: %w", dir, err)
	}
	return nil
}

func deviceID(dir string) (uint64, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return 0, fmt.Errorf("stat %s: %w", dir, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("unable to inspect filesystem device for %s", dir)
	}
	return uint64(st.Dev), nil
}

func cleanAbsolute(path string) (string, error) {
	if path == "" {
		return "", errors.New("path must not be empty")
	}
	if strings.ContainsRune(path, '\x00') {
		return "", errors.New("path must not contain NUL bytes")
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path %q must be absolute", path)
	}
	return filepath.Clean(path), nil
}

func pathPrefixes(cleanAbs string) []string {
	if cleanAbs == "/" {
		return []string{"/"}
	}
	parts := strings.Split(strings.TrimPrefix(cleanAbs, "/"), "/")
	prefixes := make([]string, 0, len(parts)+1)
	prefixes = append(prefixes, "/")
	cur := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		cur += "/" + part
		prefixes = append(prefixes, cur)
	}
	return prefixes
}
