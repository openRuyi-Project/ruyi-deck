//go:build linux

package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAcquireLockNonBlockingContention(t *testing.T) {
	dir := t.TempDir()
	lock1, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("AcquireLock 1 failed: %v", err)
	}

	if _, err := AcquireLock(dir); err == nil {
		t.Fatal("expected second AcquireLock on same dir to fail immediately")
	}

	if err := lock1.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}

	// Lock file remains on disk after release, and a new acquisition succeeds.
	if _, err := os.Lstat(filepath.Join(dir, LockFileName)); err != nil {
		t.Fatalf("lock file should remain after release: %v", err)
	}
	lock2, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("AcquireLock 2 after release failed: %v", err)
	}
	if err := lock2.Release(); err != nil {
		t.Fatalf("Release 2 failed: %v", err)
	}
}

func TestAcquireLockRejectsSymlinkLockFile(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "other")
	if err := os.WriteFile(realFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realFile, filepath.Join(dir, LockFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(dir); err == nil {
		t.Fatal("expected AcquireLock to reject symlink lock file")
	}
}

func TestCheckNoSymlinkDirsAndRemoveDirSafe(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	childDir := filepath.Join(base, "2026-11-01")
	if err := os.Mkdir(childDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Place an internal symlink pointing outside; RemoveDirSafe must NOT follow it.
	if err := os.Symlink(outside, filepath.Join(childDir, "escape")); err != nil {
		t.Fatal(err)
	}

	if err := RemoveDirSafe(base, "2026-11-01"); err != nil {
		t.Fatalf("RemoveDirSafe failed: %v", err)
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("RemoveDirSafe followed symlink and removed outside file: %v", err)
	}

	// Symlink component in path must be rejected.
	linkDir := filepath.Join(base, "linkdir")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatal(err)
	}
	if err := CheckNoSymlinkDirs(filepath.Join(linkDir, "sub")); err == nil {
		t.Fatal("expected CheckNoSymlinkDirs to reject symlink component")
	}
}

func TestReplaceSymlinkAtomic(t *testing.T) {
	dir := t.TempDir()
	if err := ReplaceSymlinkAtomic(dir, "current", "2026-11-11"); err != nil {
		t.Fatalf("ReplaceSymlinkAtomic create: %v", err)
	}
	got, err := os.Readlink(filepath.Join(dir, "current"))
	if err != nil || got != "2026-11-11" {
		t.Fatalf("Readlink = %q, err=%v", got, err)
	}
	if err := ReplaceSymlinkAtomic(dir, "current", "2026-11-12"); err != nil {
		t.Fatalf("ReplaceSymlinkAtomic update: %v", err)
	}
	got, err = os.Readlink(filepath.Join(dir, "current"))
	if err != nil || got != "2026-11-12" {
		t.Fatalf("Readlink after update = %q, err=%v", got, err)
	}
}
