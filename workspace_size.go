package gitops

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	workspaceSizeCheckInterval = time.Second
	workspaceReadOperation     = "readdir"
)

type workspaceSizePolicy uint8

const (
	workspaceSizeStrict workspaceSizePolicy = iota
	workspaceSizeLive
)

// workspaceSizeScan owns one walk; concurrent clones never share accounting state.
type workspaceSizeScan struct {
	ctx     context.Context
	root    string
	maximum int64
	policy  workspaceSizePolicy
	total   int64
}

func measureWorkspaceSize(ctx context.Context, root string, maximum int64, policy workspaceSizePolicy) (int64, error) {
	scan := workspaceSizeScan{ctx: ctx, root: filepath.Clean(root), maximum: maximum, policy: policy}
	if err := filepath.WalkDir(scan.root, scan.visit); err != nil {
		return scan.total, err
	}
	return scan.total, requireWorkspaceDirectory(scan.root)
}

func (scan *workspaceSizeScan) visit(path string, entry fs.DirEntry, walkErr error) error {
	if err := scan.ctx.Err(); err != nil {
		return err
	}
	if walkErr != nil {
		return scan.entryError(path, walkErr)
	}
	if path == scan.root && !entry.IsDir() {
		return workspaceDirectoryError(path)
	}
	info, err := entry.Info()
	if err != nil {
		return scan.entryError(path, err)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if info.Size() > scan.maximum-scan.total {
		return ErrCloneSizeLimit
	}
	scan.total += info.Size()
	return nil
}

func (scan *workspaceSizeScan) entryError(path string, err error) error {
	if scan.policy != workspaceSizeLive || path == scan.root || !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Pack publication renames children after ReadDir. Only a live scan may
	// skip those vanished names, and losing the workspace itself remains fatal.
	return requireWorkspaceDirectory(scan.root)
}

func requireWorkspaceDirectory(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return workspaceDirectoryError(root)
	}
	return nil
}

func workspaceDirectoryError(path string) error {
	return &os.PathError{Op: workspaceReadOperation, Path: path, Err: syscall.ENOTDIR}
}

func checkWorkspaceSize(ctx context.Context, root string, maximum int64) error {
	_, err := measureWorkspaceSize(ctx, root, maximum, workspaceSizeStrict)
	return err
}

func directorySize(root string) (int64, error) {
	return measureWorkspaceSize(context.Background(), root, math.MaxInt64, workspaceSizeStrict)
}

func monitorWorkspaceSize(ctx context.Context, root string, maximum int64, cancel context.CancelFunc) error {
	for {
		if _, err := measureWorkspaceSize(ctx, root, maximum, workspaceSizeLive); err != nil {
			cancel()
			return err
		}
		timer := time.NewTimer(workspaceSizeCheckInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
