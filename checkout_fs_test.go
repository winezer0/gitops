package gitops

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/helper/chroot"
	"github.com/go-git/go-billy/v5/osfs"
)

func TestCloneStatCacheBasicCachesOnlyDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	base := &countingCloneBasic{Basic: osfs.Default, lstats: make(map[string]int)}
	filesystem, err := newCloneStatCacheBasic(base, root)
	if err != nil {
		t.Fatal(err)
	}

	for _, testCase := range []struct {
		name      string
		path      string
		wantCalls int
	}{
		{name: "directory", path: "nested", wantCalls: 1},
		{name: "regular file", path: "file", wantCalls: 2},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			path := filepath.Join(filesystem.root, testCase.path)
			for range 2 {
				if _, err := filesystem.Lstat(path); err != nil {
					t.Fatal(err)
				}
			}
			if got := base.lstatCount(path); got != testCase.wantCalls {
				t.Fatalf("Lstat calls = %d, want %d", got, testCase.wantCalls)
			}
		})
	}
}

func TestCloneStatCacheBasicInvalidatesAcrossChroots(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	entry := filepath.Join(root, "nested", "entry")
	if err := os.MkdirAll(entry, 0o755); err != nil {
		t.Fatal(err)
	}

	base := &countingCloneBasic{Basic: osfs.Default, lstats: make(map[string]int)}
	filesystem, err := newCloneStatCacheBasic(base, root)
	if err != nil {
		t.Fatal(err)
	}
	entry = filepath.Join(filesystem.root, "nested", "entry")
	worktree := chroot.New(filesystem, filesystem.root)
	nested, err := worktree.Chroot("nested")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := filesystem.Lstat(entry); err != nil {
		t.Fatal(err)
	}
	if err := nested.Remove("entry"); err != nil {
		t.Fatal(err)
	}
	if _, err := filesystem.Lstat(entry); !os.IsNotExist(err) {
		t.Fatalf("Lstat after chroot removal error = %v, want not-exist", err)
	}
	if got := base.lstatCount(entry); got != 2 {
		t.Fatalf("entry Lstat calls = %d, want 2 after invalidation", got)
	}
}

func TestCloneStatCacheBasicInvalidatesRenamedDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	entry := filepath.Join(root, "nested", "entry")
	if err := os.MkdirAll(entry, 0o755); err != nil {
		t.Fatal(err)
	}

	base := &countingCloneBasic{Basic: osfs.Default, lstats: make(map[string]int)}
	filesystem, err := newCloneStatCacheBasic(base, root)
	if err != nil {
		t.Fatal(err)
	}
	entry = filepath.Join(filesystem.root, "nested", "entry")
	worktree := chroot.New(filesystem, filesystem.root)
	nested, err := worktree.Chroot("nested")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := filesystem.Lstat(entry); err != nil {
		t.Fatal(err)
	}
	if err := nested.Rename("entry", "moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := filesystem.Lstat(entry); !os.IsNotExist(err) {
		t.Fatalf("Lstat old path after rename error = %v, want not-exist", err)
	}
	if _, err := filesystem.Lstat(filepath.Join(filesystem.root, "nested", "moved")); err != nil {
		t.Fatalf("Lstat new path after rename: %v", err)
	}
	if got := base.lstatCount(entry); got != 2 {
		t.Fatalf("old path Lstat calls = %d, want 2 after invalidation", got)
	}
}

func TestCloneStatCacheBasicRejectsPathsOutsideRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	filesystem, err := newCloneStatCacheBasic(osfs.Default, root)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filesystem.root, "..", "outside")
	if _, err := filesystem.Lstat(outside); !errors.Is(err, billy.ErrCrossedBoundary) {
		t.Fatalf("Lstat outside root error = %v, want crossed-boundary", err)
	}
}

func TestCloneStatCacheBasicRejectsSymlinkEscape(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	base := &syntheticSymlinkBasic{Basic: osfs.Default, links: make(map[string]string)}
	filesystem, err := newCloneStatCacheBasic(base, root)
	if err != nil {
		t.Fatal(err)
	}
	worktree := chroot.New(filesystem, filesystem.root)
	if err := worktree.Symlink(filepath.Join("..", "outside"), "escape"); err != nil {
		t.Fatal(err)
	}
	if _, err := worktree.Open(filepath.Join("escape", "secret")); !errors.Is(err, billy.ErrCrossedBoundary) {
		t.Fatalf("open through escaping symlink error = %v, want crossed-boundary", err)
	}
}

type countingCloneBasic struct {
	billy.Basic
	mu     sync.Mutex
	lstats map[string]int
}

func (filesystem *countingCloneBasic) Lstat(name string) (os.FileInfo, error) {
	filesystem.mu.Lock()
	filesystem.lstats[cloneStatCacheKey(name)]++
	filesystem.mu.Unlock()
	symlinks, ok := filesystem.Basic.(billy.Symlink)
	if !ok {
		return nil, errors.New("base filesystem does not support Lstat")
	}
	return symlinks.Lstat(name)
}

func (filesystem *countingCloneBasic) Symlink(target, link string) error {
	symlinks, ok := filesystem.Basic.(billy.Symlink)
	if !ok {
		return errors.New("base filesystem does not support Symlink")
	}
	return symlinks.Symlink(target, link)
}

func (filesystem *countingCloneBasic) Readlink(name string) (string, error) {
	symlinks, ok := filesystem.Basic.(billy.Symlink)
	if !ok {
		return "", errors.New("base filesystem does not support Readlink")
	}
	return symlinks.Readlink(name)
}

func (filesystem *countingCloneBasic) lstatCount(name string) int {
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	return filesystem.lstats[cloneStatCacheKey(name)]
}

type syntheticSymlinkBasic struct {
	billy.Basic
	mu    sync.Mutex
	links map[string]string
}

func (filesystem *syntheticSymlinkBasic) Lstat(name string) (os.FileInfo, error) {
	filesystem.mu.Lock()
	_, ok := filesystem.links[cloneStatCacheKey(name)]
	filesystem.mu.Unlock()
	if ok {
		return syntheticSymlinkInfo{name: filepath.Base(name)}, nil
	}
	symlinks, ok := filesystem.Basic.(billy.Symlink)
	if !ok {
		return nil, errors.New("base filesystem does not support Lstat")
	}
	return symlinks.Lstat(name)
}

func (filesystem *syntheticSymlinkBasic) Symlink(target, link string) error {
	filesystem.mu.Lock()
	filesystem.links[cloneStatCacheKey(link)] = target
	filesystem.mu.Unlock()
	return nil
}

func (filesystem *syntheticSymlinkBasic) Readlink(name string) (string, error) {
	filesystem.mu.Lock()
	target, ok := filesystem.links[cloneStatCacheKey(name)]
	filesystem.mu.Unlock()
	if !ok {
		return "", os.ErrNotExist
	}
	return target, nil
}

type syntheticSymlinkInfo struct{ name string }

func (info syntheticSymlinkInfo) Name() string  { return info.name }
func (syntheticSymlinkInfo) Size() int64        { return 0 }
func (syntheticSymlinkInfo) Mode() os.FileMode  { return os.ModeSymlink }
func (syntheticSymlinkInfo) ModTime() time.Time { return time.Time{} }
func (syntheticSymlinkInfo) IsDir() bool        { return false }
func (syntheticSymlinkInfo) Sys() any           { return nil }
