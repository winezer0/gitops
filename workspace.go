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

const workspaceSizeCheckInterval = time.Second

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
	timer := time.NewTimer(workspaceSizeCheckInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if err := checkWorkspaceSize(ctx, root, maximum); err != nil {
				cancel()
				return err
			}
			timer.Reset(workspaceSizeCheckInterval)
		}
	}
}

const (
	messageWorkspaceCleanup = "clean staged workspace %q: %w"
	workspaceFileAttempts   = 10
	workspaceFileDelay      = 25 * time.Millisecond
	workspaceCleanupTimeout = 5 * time.Second
	windowsAccessDenied     = syscall.Errno(5)
	windowsSharingViolation = syscall.Errno(32)
	windowsLockViolation    = syscall.Errno(33)
)

// retryWorkspaceOperation bounds Windows file-lock retries and respects cancellation.
func retryWorkspaceOperation(ctx context.Context, operation func() error) error {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := operation()
		if err == nil || runtime.GOOS != "windows" || attempt >= workspaceFileAttempts {
			return err
		}
		if !errors.Is(err, windowsAccessDenied) && !errors.Is(err, windowsSharingViolation) && !errors.Is(err, windowsLockViolation) {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt) * workspaceFileDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(ctx.Err(), err)
		case <-timer.C:
		}
	}
}

// renameWorkspace applies the shared file-lock policy to directory publication.
func renameWorkspace(ctx context.Context, source, destination string, rename func(string, string) error) error {
	return retryWorkspaceOperation(ctx, func() error { return rename(source, destination) })
}

// cleanupWorkspace preserves both the operation failure and any bounded cleanup failure.
func cleanupWorkspace(path string, operationErr error, removeAll func(string) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), workspaceCleanupTimeout)
	defer cancel()
	err := retryWorkspaceOperation(ctx, func() error { return removeAll(path) })
	if err != nil {
		cleanup := operationError(fmt.Errorf(messageWorkspaceCleanup, path, err))
		if operationErr == nil {
			return cleanup
		}
		return &workspaceCleanupFailure{primary: operationErr, cleanup: cleanup}
	}
	return operationErr
}

// workspaceFilesystem keeps failure injection local to the publication transaction.
type workspaceFilesystem struct {
	rename    func(string, string) error
	removeAll func(string) error
}

// publishWorkspace publishes atomically and restores the original even after cancellation.
func publishWorkspace(ctx context.Context, staging, destination string, replaceExisting bool, files workspaceFilesystem) error {
	if !replaceExisting {
		return renameWorkspace(ctx, staging, destination, files.rename)
	}
	parent := filepath.Dir(destination)
	backup, err := os.MkdirTemp(parent, "."+filepath.Base(destination)+".gitops-backup-")
	if err != nil {
		return err
	}
	if err := os.Remove(backup); err != nil {
		return err
	}
	if err := renameWorkspace(ctx, destination, backup, files.rename); err != nil {
		return err
	}
	if err := renameWorkspace(ctx, staging, destination, files.rename); err != nil {
		if restoreErr := renameWorkspace(context.WithoutCancel(ctx), backup, destination, files.rename); restoreErr != nil {
			return errors.Join(fmt.Errorf("publish staged workspace: %w", err), fmt.Errorf("original workspace remains at %q: %w", backup, restoreErr))
		}
		return fmt.Errorf("publish staged workspace: %w", err)
	}
	if err := retryWorkspaceOperation(context.WithoutCancel(ctx), func() error { return files.removeAll(backup) }); err != nil {
		return fmt.Errorf("new workspace was published but backup %q could not be removed: %w", backup, err)
	}
	return nil
}

// workspaceCleanupFailure retains both causes without promoting cleanup to the
// primary diagnostic. Cleanup runs only after the engine releases its resources.
type workspaceCleanupFailure struct{ primary, cleanup error }

func (failure *workspaceCleanupFailure) Error() string {
	return errors.Join(failure.primary, failure.cleanup).Error()
}
func (failure *workspaceCleanupFailure) Unwrap() []error {
	return []error{failure.primary, failure.cleanup}
}
