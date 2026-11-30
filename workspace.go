package gitops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

func checkWorkspaceSize(ctx context.Context, root string, maximum int64) error {
	var total int64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if info.Size() > maximum-total {
			return ErrCloneSizeLimit
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

func directorySize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, err
}

func monitorWorkspaceSize(ctx context.Context, root string, maximum int64, cancel context.CancelFunc) error {
	if err := checkWorkspaceSize(ctx, root, maximum); err != nil {
		cancel()
		return err
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := checkWorkspaceSize(ctx, root, maximum); err != nil {
				cancel()
				return err
			}
		}
	}
}

const (
	workspaceRenameAttempts = 10
	workspaceRenameDelay    = 25 * time.Millisecond
	windowsAccessDenied     = syscall.Errno(5)
	windowsSharingViolation = syscall.Errno(32)
	windowsLockViolation    = syscall.Errno(33)
)

// renameWorkspace retries only Windows file-lock errors with bounded, cancellable waits.
func renameWorkspace(ctx context.Context, source, destination string, rename func(string, string) error) error {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := rename(source, destination)
		if err == nil || runtime.GOOS != "windows" || attempt >= workspaceRenameAttempts {
			return err
		}
		if !errors.Is(err, windowsAccessDenied) && !errors.Is(err, windowsSharingViolation) && !errors.Is(err, windowsLockViolation) {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt) * workspaceRenameDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(ctx.Err(), err)
		case <-timer.C:
		}
	}
}

// publishWorkspace publishes atomically and restores the original even after cancellation.
func publishWorkspace(ctx context.Context, staging, destination string, replaceExisting bool) error {
	if !replaceExisting {
		return renameWorkspace(ctx, staging, destination, os.Rename)
	}
	parent := filepath.Dir(destination)
	backup, err := os.MkdirTemp(parent, "."+filepath.Base(destination)+".gitops-backup-")
	if err != nil {
		return err
	}
	if err := os.Remove(backup); err != nil {
		return err
	}
	if err := renameWorkspace(ctx, destination, backup, os.Rename); err != nil {
		return err
	}
	if err := renameWorkspace(ctx, staging, destination, os.Rename); err != nil {
		if restoreErr := renameWorkspace(context.WithoutCancel(ctx), backup, destination, os.Rename); restoreErr != nil {
			return errors.Join(fmt.Errorf("publish staged workspace: %w", err), fmt.Errorf("original workspace remains at %q: %w", backup, restoreErr))
		}
		return fmt.Errorf("publish staged workspace: %w", err)
	}
	if err := os.RemoveAll(backup); err != nil {
		return fmt.Errorf("new workspace was published but backup %q could not be removed: %w", backup, err)
	}
	return nil
}
