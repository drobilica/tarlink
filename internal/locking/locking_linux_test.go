//go:build linux

package locking

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConflictAndIdempotentRelease(t *testing.T) {
	p := t.TempDir() + "/a.lock"
	a, err := Acquire(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := AcquireWithTimeout(ctx, p, 50*time.Millisecond); !errors.Is(err, ErrConflict) {
		t.Fatalf("err=%v", err)
	}
	if err := a.Release(); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestRejectsSymlinkLockPath(t *testing.T) {
	d := t.TempDir()
	target := filepath.Join(d, "target")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(d, "lock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireWithTimeout(context.Background(), link, 20*time.Millisecond); err == nil {
		t.Fatal("symlink lock accepted")
	}
}

func TestAcquireNoCreateOpensReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the file permission check this test relies on")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "lock")
	if err := os.WriteFile(path, nil, 0444); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireNoCreateWithTimeout(context.Background(), path, 20*time.Millisecond)
	if err != nil {
		t.Fatalf("read-only lock file rejected: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing.lock")
	if _, err := AcquireNoCreateWithTimeout(context.Background(), missing, 20*time.Millisecond); err == nil {
		t.Fatal("missing lock file was created")
	}
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing lock file appeared: %v", err)
	}
}

func TestAcquireNoCreateSharedExcludesWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := AcquireNoCreateWithTimeout(context.Background(), path, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := AcquireWithTimeout(ctx, path, 50*time.Millisecond); !errors.Is(err, ErrConflict) {
		t.Fatalf("writer acquired while reader held: %v", err)
	}
	if err := reader.Release(); err != nil {
		t.Fatal(err)
	}
	writer, err := AcquireWithTimeout(context.Background(), path, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if _, err := AcquireNoCreateWithTimeout(ctx2, path, 50*time.Millisecond); !errors.Is(err, ErrConflict) {
		t.Fatalf("reader acquired while writer held: %v", err)
	}
}

func TestDirectoryLockSharesIdentityAcrossAcquisitions(t *testing.T) {
	directory := t.TempDir()
	first, err := AcquireDirectoryWithTimeout(context.Background(), directory, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := AcquireDirectoryWithTimeout(ctx, directory, 20*time.Millisecond); !errors.Is(err, ErrConflict) {
		t.Fatalf("second directory lock error = %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireDirectoryWithTimeout(context.Background(), directory, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("reacquire directory lock error = %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotReadersExcludeLifecycleWriter(t *testing.T) {
	root := t.TempDir()
	for range 2 {
		lock, err := ReadDirectoryWithTimeout(t.Context(), root, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Release()
	}
	if lock, err := AcquireDirectoryWithTimeout(t.Context(), root, 20*time.Millisecond); !errors.Is(err, ErrConflict) {
		if lock != nil {
			lock.Release()
		}
		t.Fatalf("writer: %v", err)
	}
}
