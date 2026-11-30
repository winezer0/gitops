package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// localFixture creates a real isolated repository without invoking system Git.
func localFixture(t *testing.T) (*Client, *git.Repository, string) {
	t.Helper()
	root := t.TempDir()
	repository, err := git.PlainInit(root, false)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{})
	if err != nil {
		t.Fatal(err)
	}
	return client, repository, root
}

// localWrite writes a file below the fixture root.
func localWrite(t *testing.T, root, path, content string) {
	t.Helper()
	target := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

// localCommit stages all changes and writes a deterministic commit.
func localCommit(t *testing.T, repository *git.Repository) string {
	t.Helper()
	worktree, err := repository.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := worktree.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	hash, err := worktree.Commit("fixture", &git.CommitOptions{Author: &object.Signature{Name: "fixture", Email: "fixture@example.com", When: time.Unix(1700000000, 0)}})
	if err != nil {
		t.Fatal(err)
	}
	return hash.String()
}

// TestLocalRepositoryOperations verifies real reference resolution and commit differences.
func TestLocalRepositoryOperations(t *testing.T) {
	client, repository, root := localFixture(t)
	state, err := client.InspectRepository(t.Context(), LocalRequest{Path: root})
	if err != nil || !state.Empty || state.Bare {
		t.Fatalf("empty repository: %+v %v", state, err)
	}
	localWrite(t, root, "nested/first.txt", "first\n")
	localWrite(t, root, "deleted.txt", "deleted\n")
	first := localCommit(t, repository)
	if _, err := repository.CreateTag("release", plumbing.NewHash(first), &git.CreateTagOptions{Tagger: &object.Signature{Name: "fixture", Email: "fixture@example.com", When: time.Unix(1700000000, 0)}, Message: "release"}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"HEAD", "release", first} {
		resolved, err := client.ResolveCommit(t.Context(), ResolveCommitRequest{Path: filepath.Join(root, "nested"), Ref: ref})
		if err != nil || resolved.Commit != first || len(resolved.Parents) != 0 {
			t.Fatalf("resolve %s: %+v %v", ref, resolved, err)
		}
	}
	initial, err := client.ChangedFiles(t.Context(), ChangedFilesRequest{Path: root, Mode: ChangeSingleCommit, Commit: first})
	wantInitial := []FileChange{{Kind: ChangeAdded, Path: "deleted.txt"}, {Kind: ChangeAdded, Path: "nested/first.txt"}}
	if err != nil || !reflect.DeepEqual(initial, wantInitial) {
		t.Fatalf("initial: %#v %v", initial, err)
	}
	if err := os.Rename(filepath.Join(root, "nested/first.txt"), filepath.Join(root, "nested/renamed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "deleted.txt")); err != nil {
		t.Fatal(err)
	}
	localWrite(t, root, "added.txt", "added\n")
	second := localCommit(t, repository)
	expected := []FileChange{{Kind: ChangeAdded, Path: "added.txt"}, {Kind: ChangeDeleted, OldPath: "deleted.txt"}, {Kind: ChangeRenamed, OldPath: "nested/first.txt", Path: "nested/renamed.txt"}}
	for _, request := range []ChangedFilesRequest{
		{Path: root, Mode: ChangeBetweenCommits, From: first, To: second},
		{Path: root, Mode: ChangeSingleCommit, Commit: second},
	} {
		changes, err := client.ChangedFiles(t.Context(), request)
		if err != nil || !reflect.DeepEqual(changes, expected) {
			t.Fatalf("changes: %#v %v", changes, err)
		}
	}
	resolved, err := client.ResolveCommit(t.Context(), ResolveCommitRequest{Path: root})
	if err != nil || !reflect.DeepEqual(resolved, CommitResult{Commit: second, Parents: []string{first}}) {
		t.Fatalf("parents: %+v %v", resolved, err)
	}
	state, err = client.InspectRepository(t.Context(), LocalRequest{Path: filepath.Join(root, "nested")})
	if err != nil || state.Commit != second || !localSameDirectory(t, state.Path, root) || state.Branch == "" {
		t.Fatalf("inspect: %+v %v", state, err)
	}
}

// TestLocalWorkingTree verifies index, worktree, untracked, and ignored file handling.
func TestLocalWorkingTree(t *testing.T) {
	client, repository, root := localFixture(t)
	for _, name := range []string{"modified.txt", "deleted.txt", "staged.txt", "rename.txt"} {
		localWrite(t, root, name, name+"\n")
	}
	localWrite(t, root, ".gitignore", "ignored/\n")
	head := localCommit(t, repository)
	localWrite(t, root, "modified.txt", "changed\n")
	if err := os.Remove(filepath.Join(root, "deleted.txt")); err != nil {
		t.Fatal(err)
	}
	worktree, _ := repository.Worktree()
	if _, err := worktree.Move("rename.txt", "renamed.txt"); err != nil {
		t.Fatal(err)
	}
	localWrite(t, root, "staged.txt", "staged\n")
	if _, err := worktree.Add("staged.txt"); err != nil {
		t.Fatal(err)
	}
	localWrite(t, root, "untracked/deep.txt", "new\n")
	localWrite(t, root, "ignored/file.txt", "ignored\n")
	indexBefore, indexErr := os.ReadFile(filepath.Join(root, ".git", "index"))
	if indexErr != nil {
		t.Fatal(indexErr)
	}
	before, err := worktree.Status()
	if err != nil {
		t.Fatal(err)
	}
	changes, err := client.ChangedFiles(t.Context(), ChangedFilesRequest{Path: root, Mode: ChangeWorkingTree})
	expected := []FileChange{{Kind: ChangeDeleted, OldPath: "deleted.txt"}, {Kind: ChangeModified, OldPath: "modified.txt", Path: "modified.txt"}, {Kind: ChangeRenamed, OldPath: "rename.txt", Path: "renamed.txt"}, {Kind: ChangeModified, OldPath: "staged.txt", Path: "staged.txt"}, {Kind: ChangeUntracked, Path: "untracked/deep.txt"}}
	if err != nil || !reflect.DeepEqual(changes, expected) {
		t.Fatalf("working tree: %#v %v", changes, err)
	}
	indexAfter, indexErr := os.ReadFile(filepath.Join(root, ".git", "index"))
	if indexErr != nil || !reflect.DeepEqual(indexBefore, indexAfter) {
		t.Fatalf("index changed: %v", indexErr)
	}
	after, err := worktree.Status()
	current, _ := repository.Head()
	if err != nil || !reflect.DeepEqual(before, after) || current.Hash().String() != head {
		t.Fatalf("repository was changed: %v", err)
	}
}

// TestLocalOperationErrors verifies request validation and cancellation across public operations.
func TestLocalOperationErrors(t *testing.T) {
	client, _, root := localFixture(t)
	for _, request := range []ChangedFilesRequest{
		{Path: root}, {Path: root, Mode: ChangeWorkingTree, Commit: "HEAD"},
		{Path: root, Mode: ChangeBetweenCommits, From: "HEAD"},
		{Path: root, Mode: ChangeSingleCommit, Commit: "HEAD", To: "HEAD"},
		{Path: root, Mode: ChangeWorkingTree, Timeout: -time.Second},
	} {
		if _, err := client.ChangedFiles(t.Context(), request); !errors.Is(err, ErrInvalidLocalRequest) || ErrorCode(err) != string(ErrorInvalidInput) {
			t.Fatalf("invalid request: %+v %v", request, err)
		}
	}
	for _, ref := range []string{"missing", "--bad"} {
		if _, err := client.ResolveCommit(t.Context(), ResolveCommitRequest{Path: root, Ref: ref}); !errors.Is(err, ErrInvalidReference) {
			t.Fatalf("invalid ref: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.InspectRepository(ctx, LocalRequest{Path: root}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := client.ResolveCommit(ctx, ResolveCommitRequest{Path: root}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := client.ChangedFiles(ctx, ChangedFilesRequest{Path: root, Mode: ChangeWorkingTree}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := client.InspectRepository(t.Context(), LocalRequest{}); !errors.Is(err, ErrInvalidLocalRequest) {
		t.Fatal(err)
	}
	// Go may place test directories below an enclosing repository via GOTMPDIR.
	// Native discovery must still accept real repository subdirectories.
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	nonRepository, err := os.MkdirTemp(cache, "gitops-non-repository-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(nonRepository); err != nil {
			t.Error(err)
		}
	})
	if _, err := client.ResolveCommit(t.Context(), ResolveCommitRequest{Path: nonRepository}); ErrorCode(err) != string(ErrorNotFound) {
		t.Fatal(err)
	}
}

// TestLocalWorkingTreeCombinedStates verifies that paths selected for scanning actually exist.
func TestLocalWorkingTreeCombinedStates(t *testing.T) {
	for _, name := range []string{"staged_then_deleted", "deleted_then_recreated", "staged_then_modified"} {
		t.Run(name, func(t *testing.T) {
			client, repository, root := localFixture(t)
			localWrite(t, root, "base.txt", "base\n")
			localCommit(t, repository)
			worktree, _ := repository.Worktree()
			expected := FileChange{Kind: ChangeModified, OldPath: "base.txt", Path: "base.txt"}
			switch name {
			case "staged_then_deleted":
				localWrite(t, root, "added.txt", "new\n")
				if _, err := worktree.Add("added.txt"); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(root, "added.txt")); err != nil {
					t.Fatal(err)
				}
				expected = FileChange{Kind: ChangeDeleted, OldPath: "added.txt"}
			case "deleted_then_recreated":
				if _, err := worktree.Remove("base.txt"); err != nil {
					t.Fatal(err)
				}
				localWrite(t, root, "base.txt", "recreated\n")
			case "staged_then_modified":
				localWrite(t, root, "base.txt", "staged\n")
				if _, err := worktree.Add("base.txt"); err != nil {
					t.Fatal(err)
				}
				localWrite(t, root, "base.txt", "unstaged\n")
			}
			actual, err := client.ChangedFiles(t.Context(), ChangedFilesRequest{Path: root, Mode: ChangeWorkingTree})
			if err != nil || !reflect.DeepEqual(actual, []FileChange{expected}) {
				state, _ := worktree.StatusWithOptions(git.StatusOptions{Strategy: git.Preload})
				t.Fatalf("combined status: %#v %v raw=%#v", actual, err, state.File("base.txt"))
			}
		})
	}
}

// TestLocalBareAndDetached verifies read-only operations without an attached branch.
func TestLocalBareAndDetached(t *testing.T) {
	client, repository, root := localFixture(t)
	localWrite(t, root, "main.txt", "first\n")
	first := localCommit(t, repository)
	localWrite(t, root, "main.txt", "second\n")
	second := localCommit(t, repository)
	resolved, err := client.ResolveCommit(t.Context(), ResolveCommitRequest{Path: root, Ref: "HEAD^"})
	if err != nil || resolved.Commit != first {
		t.Fatalf("parent expression: %+v %v", resolved, err)
	}
	if err := repository.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, plumbing.NewHash(second))); err != nil {
		t.Fatal(err)
	}
	state, err := client.InspectRepository(t.Context(), LocalRequest{Path: root})
	if err != nil || state.Branch != "" || state.Commit != second {
		t.Fatalf("detached: %+v %v", state, err)
	}
	bareRoot := t.TempDir()
	if _, err := git.PlainInit(bareRoot, true); err != nil {
		t.Fatal(err)
	}
	state, err = client.InspectRepository(t.Context(), LocalRequest{Path: bareRoot})
	if err != nil || !state.Bare || !state.Empty {
		t.Fatalf("bare: %+v %v", state, err)
	}
	if _, err := client.ChangedFiles(t.Context(), ChangedFilesRequest{Path: bareRoot, Mode: ChangeWorkingTree}); err == nil {
		t.Fatal("bare worktree accepted")
	}
}

// TestLocalEmptyWorktreeAndMerge verifies unborn worktrees and ordered merge parents.
func TestLocalEmptyWorktreeAndMerge(t *testing.T) {
	client, repository, root := localFixture(t)
	localWrite(t, root, "new.txt", "new\n")
	changes, err := client.ChangedFiles(t.Context(), ChangedFilesRequest{Path: root, Mode: ChangeWorkingTree})
	if err != nil || !reflect.DeepEqual(changes, []FileChange{{Kind: ChangeUntracked, Path: "new.txt"}}) {
		t.Fatalf("unborn: %#v %v", changes, err)
	}
	first := localCommit(t, repository)
	localWrite(t, root, "new.txt", "updated\n")
	second := localCommit(t, repository)
	worktree, _ := repository.Worktree()
	merged, err := worktree.Commit("merge", &git.CommitOptions{AllowEmptyCommits: true, Parents: []plumbing.Hash{plumbing.NewHash(second), plumbing.NewHash(first)}, Author: &object.Signature{Name: "fixture", Email: "fixture@example.com", When: time.Unix(1700000000, 0)}})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := client.ResolveCommit(t.Context(), ResolveCommitRequest{Path: root, Ref: merged.String()})
	if err != nil || !reflect.DeepEqual(resolved.Parents, []string{second, first}) {
		t.Fatalf("merge: %+v %v", resolved, err)
	}
	changes, err = client.ChangedFiles(t.Context(), ChangedFilesRequest{Path: root, Mode: ChangeSingleCommit, Commit: merged.String()})
	if err != nil || !reflect.DeepEqual(changes, []FileChange{}) {
		t.Fatalf("first parent: %#v %v", changes, err)
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := client.ResolveCommit(expired, ResolveCommitRequest{Path: root}); !errors.Is(err, context.DeadlineExceeded) || ErrorCode(err) != string(ErrorTimeout) {
		t.Fatal(err)
	}
}

// TestLocalLinkedWorktree verifies shared object storage and a detached linked HEAD.
func TestLocalLinkedWorktree(t *testing.T) {
	client, repository, root := localFixture(t)
	localWrite(t, root, "main.txt", "main\n")
	head := localCommit(t, repository)
	linked := t.TempDir()
	gitdir := filepath.Join(root, ".git", "worktrees", "linked")
	localWrite(t, gitdir, "HEAD", head+"\n")
	localWrite(t, gitdir, "commondir", "../..\n")
	localWrite(t, gitdir, "gitdir", filepath.ToSlash(filepath.Join(linked, ".git"))+"\n")
	localWrite(t, linked, ".git", "gitdir: "+filepath.ToSlash(gitdir)+"\n")
	state, err := client.InspectRepository(t.Context(), LocalRequest{Path: linked})
	if err != nil || !localSameDirectory(t, state.Path, linked) || state.Commit != head || state.Branch != "" {
		t.Fatalf("linked: %+v %v", state, err)
	}
	resolved, err := client.ResolveCommit(t.Context(), ResolveCommitRequest{Path: linked})
	if err != nil || resolved.Commit != head {
		t.Fatalf("linked commit: %+v %v", resolved, err)
	}
}

// localSameDirectory compares filesystem identity across Windows path aliases and casing.
func localSameDirectory(t *testing.T, actual, expected string) bool {
	t.Helper()
	actualInfo, err := os.Stat(actual)
	if err != nil {
		t.Fatal(err)
	}
	expectedInfo, err := os.Stat(expected)
	if err != nil {
		t.Fatal(err)
	}
	return actualInfo.IsDir() && expectedInfo.IsDir() && os.SameFile(actualInfo, expectedInfo)
}
