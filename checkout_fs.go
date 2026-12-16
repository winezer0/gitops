package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/helper/chroot"
	"github.com/go-git/go-billy/v5/osfs"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/cache"
	gitfilesystem "github.com/go-git/go-git/v5/storage/filesystem"
)

// cloneContextWithStatCache retains go-billy's chroot and go-git's worktree
// path checks, while caching their shared Lstat calls during a fresh clone.
func cloneContextWithStatCache(ctx context.Context, destination string, options *git.CloneOptions, owner *cloneFileOwner, request CloneRequest) (*git.Repository, error) {
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(destination)
	if err != nil {
		return nil, err
	}
	if len(entries) != 0 {
		return nil, git.ErrRepositoryAlreadyExists
	}
	if err := os.Mkdir(filepath.Join(destination, git.GitDirName), 0o755); err != nil {
		return nil, err
	}

	root, err := filepath.Abs(destination)
	if err != nil {
		return nil, err
	}
	filesystem, err := newCloneStatCacheBasic(osfs.Default, root)
	if err != nil {
		return nil, err
	}
	filesystem.owner = owner
	worktree := chroot.New(filesystem, filesystem.root)
	dotGit, err := worktree.Chroot(git.GitDirName)
	if err != nil {
		return nil, err
	}
	storer := gitfilesystem.NewStorage(dotGit, cache.NewObjectLRUDefault())
	return git.CloneContext(ctx, &cloneTransferStorage{Storage: storer, request: request}, worktree, options)
}

// cloneStatCacheBasic sits below ChrootHelper so it caches both the helper's
// internal symlink checks and go-git's worktree path checks. The base is the
// same raw OS filesystem used by go-billy's ChrootOS implementation.
type cloneStatCacheBasic struct {
	billy.Basic
	owner       *cloneFileOwner
	root        string
	mu          sync.Mutex
	directories map[string]os.FileInfo
}

func newCloneStatCacheBasic(base billy.Basic, root string) (*cloneStatCacheBasic, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	return &cloneStatCacheBasic{Basic: base, root: filepath.Clean(resolved), directories: make(map[string]os.FileInfo), owner: &cloneFileOwner{}}, nil
}

func (filesystem *cloneStatCacheBasic) Lstat(name string) (os.FileInfo, error) {
	path, key, err := filesystem.checkedPath(name)
	if err != nil {
		return nil, err
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	if info, ok := filesystem.directories[key]; ok {
		return info, nil
	}
	symlinks, ok := filesystem.Basic.(billy.Symlink)
	if !ok {
		return nil, errors.New("clone filesystem does not support Lstat")
	}
	info, err := symlinks.Lstat(path)
	if err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		filesystem.directories[key] = info
	}
	return info, err
}

func (filesystem *cloneStatCacheBasic) Open(name string) (billy.File, error) {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return nil, err
	}
	return filesystem.owner.track(filesystem.Basic.Open(path))
}

func (filesystem *cloneStatCacheBasic) OpenFile(name string, flag int, perm os.FileMode) (billy.File, error) {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return nil, err
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	file, err := filesystem.Basic.OpenFile(path, flag, perm)
	if err == nil {
		filesystem.invalidateLocked(path)
	}
	return filesystem.owner.track(file, err)
}

func (filesystem *cloneStatCacheBasic) Create(name string) (billy.File, error) {
	return filesystem.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o666)
}

func (filesystem *cloneStatCacheBasic) Stat(name string) (os.FileInfo, error) {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return nil, err
	}
	return filesystem.Basic.Stat(path)
}

func (filesystem *cloneStatCacheBasic) Rename(oldName, newName string) error {
	oldPath, _, err := filesystem.checkedPath(oldName)
	if err != nil {
		return err
	}
	newPath, _, err := filesystem.checkedPath(newName)
	if err != nil {
		return err
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	if err := filesystem.Basic.Rename(oldPath, newPath); err != nil {
		return err
	}
	filesystem.invalidateLocked(oldPath, newPath)
	return nil
}

func (filesystem *cloneStatCacheBasic) Remove(name string) error {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return err
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	if err := filesystem.Basic.Remove(path); err != nil {
		return err
	}
	filesystem.invalidateLocked(path)
	return nil
}

func (filesystem *cloneStatCacheBasic) Join(elements ...string) string {
	return filesystem.Basic.Join(elements...)
}

func (filesystem *cloneStatCacheBasic) ReadDir(name string) ([]os.FileInfo, error) {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return nil, err
	}
	directories, ok := filesystem.Basic.(billy.Dir)
	if !ok {
		return nil, errors.New("clone filesystem does not support ReadDir")
	}
	return directories.ReadDir(path)
}

func (filesystem *cloneStatCacheBasic) MkdirAll(name string, perm os.FileMode) error {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return err
	}
	directories, ok := filesystem.Basic.(billy.Dir)
	if !ok {
		return errors.New("clone filesystem does not support MkdirAll")
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	if err := directories.MkdirAll(path, perm); err != nil {
		return err
	}
	filesystem.invalidateLocked(path)
	return nil
}

func (filesystem *cloneStatCacheBasic) TempFile(directory, prefix string) (billy.File, error) {
	path, _, err := filesystem.checkedPath(directory)
	if err != nil {
		return nil, err
	}
	temporaryFiles, ok := filesystem.Basic.(billy.TempFile)
	if !ok {
		return nil, errors.New("clone filesystem does not support TempFile")
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	file, err := temporaryFiles.TempFile(path, prefix)
	if err == nil {
		filesystem.invalidateLocked(path)
	}
	return filesystem.owner.track(file, err)
}

func (filesystem *cloneStatCacheBasic) Symlink(target, link string) error {
	path, _, err := filesystem.checkedPath(link)
	if err != nil {
		return err
	}
	symlinks, ok := filesystem.Basic.(billy.Symlink)
	if !ok {
		return errors.New("clone filesystem does not support Symlink")
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	if err := symlinks.Symlink(target, path); err != nil {
		return err
	}
	filesystem.invalidateLocked(path)
	return nil
}

func (filesystem *cloneStatCacheBasic) Readlink(name string) (string, error) {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return "", err
	}
	symlinks, ok := filesystem.Basic.(billy.Symlink)
	if !ok {
		return "", errors.New("clone filesystem does not support Readlink")
	}
	return symlinks.Readlink(path)
}

func (filesystem *cloneStatCacheBasic) Chmod(name string, mode os.FileMode) error {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return err
	}
	permissions, ok := filesystem.Basic.(billy.Chmod)
	if !ok {
		return errors.New("clone filesystem does not support Chmod")
	}
	return permissions.Chmod(path, mode)
}

func (filesystem *cloneStatCacheBasic) RemoveAll(name string) error {
	path, _, err := filesystem.checkedPath(name)
	if err != nil {
		return err
	}
	if cloneStatCacheKey(path) == cloneStatCacheKey(filesystem.root) {
		return billy.ErrCrossedBoundary
	}
	removeAll, ok := filesystem.Basic.(interface{ RemoveAll(string) error })
	if !ok {
		return errors.New("clone filesystem does not support RemoveAll")
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	if err := removeAll.RemoveAll(path); err != nil {
		return err
	}
	filesystem.invalidateLocked(path)
	return nil
}

func (filesystem *cloneStatCacheBasic) Capabilities() billy.Capability {
	return billy.Capabilities(filesystem.Basic)
}

func (filesystem *cloneStatCacheBasic) checkedPath(name string) (string, string, error) {
	path := filepath.Clean(name)
	if !filepath.IsAbs(path) {
		return "", "", billy.ErrCrossedBoundary
	}
	relative, err := filepath.Rel(filesystem.root, path)
	if err != nil {
		return "", "", err
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", "", billy.ErrCrossedBoundary
	}
	return path, cloneStatCacheKey(path), nil
}

func (filesystem *cloneStatCacheBasic) invalidateLocked(paths ...string) {
	for _, path := range paths {
		prefix := cloneStatCacheKey(path)
		if prefix == cloneStatCacheKey(filesystem.root) {
			clear(filesystem.directories)
			continue
		}
		for key := range filesystem.directories {
			if key == prefix || strings.HasPrefix(key, prefix+"/") {
				delete(filesystem.directories, key)
			}
		}
	}
}

func cloneStatCacheKey(path string) string {
	key := filepath.ToSlash(filepath.Clean(path))
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}
