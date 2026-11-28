package gitops

import "time"

// LocalRequest identifies a repository, optionally from a worktree subdirectory.
type LocalRequest struct {
	Path    string
	Timeout time.Duration
}

// RepositoryState describes local repository identity without changing its files.
type RepositoryState struct {
	Path   string
	Commit string
	Branch string
	Bare   bool
	Empty  bool
}

// ResolveCommitRequest resolves a local reference; an empty Ref means HEAD.
type ResolveCommitRequest struct {
	Path    string
	Ref     string
	Timeout time.Duration
}

// CommitResult contains a resolved commit and its ordered parent IDs.
type CommitResult struct {
	Commit  string
	Parents []string
}

// ChangeMode selects exactly one comparison contract.
type ChangeMode string

const (
	ChangeBetweenCommits ChangeMode = "between_commits"
	ChangeSingleCommit   ChangeMode = "single_commit"
	ChangeWorkingTree    ChangeMode = "working_tree"
)

// ChangedFilesRequest selects a comparison. From and To are used for ranges;
// Commit is used for single-commit comparisons. Working-tree mode accepts neither.
type ChangedFilesRequest struct {
	Path    string
	Mode    ChangeMode
	From    string
	To      string
	Commit  string
	Timeout time.Duration
}

// ChangeKind describes a file change without exposing engine-specific types.
type ChangeKind string

const (
	ChangeAdded     ChangeKind = "added"
	ChangeModified  ChangeKind = "modified"
	ChangeDeleted   ChangeKind = "deleted"
	ChangeRenamed   ChangeKind = "renamed"
	ChangeUntracked ChangeKind = "untracked"
)

// FileChange uses slash-separated repository-relative paths. Deleted files have
// only OldPath; additions have only Path. Renames contain both paths.
type FileChange struct {
	Kind    ChangeKind
	OldPath string
	Path    string
}
