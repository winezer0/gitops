package gitops

import (
	"context"
	"fmt"
	"sort"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// ChangedFiles lists repository-relative changes without fetching or modifying files.
func (client *Client) ChangedFiles(ctx context.Context, request ChangedFilesRequest) ([]FileChange, error) {
	ctx, cancel, err := client.localContext(ctx, LocalRequest{Path: request.Path, Timeout: request.Timeout})
	if err != nil {
		return nil, operationError(err)
	}
	defer cancel()
	if err := validateChangeRequest(request); err != nil {
		return nil, operationError(err)
	}
	repository, _, err := openLocalRepository(request.Path)
	if err != nil {
		return nil, operationError(err)
	}
	var changes []FileChange
	if request.Mode == ChangeWorkingTree {
		changes, err = workingTreeChanges(ctx, repository)
	} else {
		changes, err = commitChanges(ctx, repository, request)
	}
	if ctx.Err() != nil {
		return nil, operationError(ctx.Err())
	}
	if err != nil {
		return nil, operationError(err)
	}
	sort.Slice(changes, func(i, j int) bool {
		left, right := changePath(changes[i]), changePath(changes[j])
		if left != right {
			return left < right
		}
		return changes[i].OldPath < changes[j].OldPath
	})
	return changes, nil
}

// validateChangeRequest rejects ambiguous or incomplete comparison modes.
func validateChangeRequest(request ChangedFilesRequest) error {
	switch request.Mode {
	case ChangeWorkingTree:
		if request.From == "" && request.To == "" && request.Commit == "" {
			return nil
		}
	case ChangeBetweenCommits:
		if request.From != "" && request.To != "" && request.Commit == "" {
			return nil
		}
	case ChangeSingleCommit:
		if request.From == "" && request.To == "" && request.Commit != "" {
			return nil
		}
	}
	return fmt.Errorf("%w: comparison mode and references do not match", ErrInvalidLocalRequest)
}

// changePath returns the current path or the deleted path for deterministic ordering.
func changePath(change FileChange) string {
	if change.Path != "" {
		return change.Path
	}
	return change.OldPath
}

// commitChanges compares commit trees, treating an initial commit as an empty-tree diff.
func commitChanges(ctx context.Context, repository *git.Repository, request ChangedFilesRequest) ([]FileChange, error) {
	target := request.To
	if request.Mode == ChangeSingleCommit {
		target = request.Commit
	}
	head, err := resolveLocalCommit(repository, target)
	if err != nil {
		return nil, err
	}
	after, err := head.Tree()
	if err != nil {
		return nil, err
	}
	var before *object.Tree
	if request.Mode == ChangeBetweenCommits {
		base, resolveErr := resolveLocalCommit(repository, request.From)
		if resolveErr != nil {
			return nil, resolveErr
		}
		before, err = base.Tree()
	} else if len(head.ParentHashes) != 0 {
		parent, parentErr := head.Parent(0)
		if parentErr != nil {
			return nil, parentErr
		}
		before, err = parent.Tree()
	}
	if err != nil {
		return nil, err
	}
	changes, err := object.DiffTreeWithOptions(ctx, before, after, object.DefaultDiffTreeOptions)
	if err != nil {
		return nil, err
	}
	result := make([]FileChange, 0, len(changes))
	for _, change := range changes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item := FileChange{OldPath: change.From.Name, Path: change.To.Name, Kind: ChangeModified}
		switch {
		case item.OldPath == "":
			item.Kind = ChangeAdded
		case item.Path == "":
			item.Kind = ChangeDeleted
		case item.OldPath != item.Path:
			item.Kind = ChangeRenamed
		}
		result = append(result, item)
	}
	return result, nil
}

// workingTreeChanges combines index and worktree status, preserving rename sources.
func workingTreeChanges(ctx context.Context, repository *git.Repository) ([]FileChange, error) {
	worktree, err := repository.Worktree()
	if err != nil {
		return nil, err
	}
	status, err := worktree.StatusWithOptions(git.StatusOptions{Strategy: git.Preload})
	if err != nil {
		return nil, err
	}
	headTree, err := localHeadTree(repository)
	if err != nil {
		return nil, err
	}
	renames, err := stagedRenames(ctx, repository, status, headTree)
	if err != nil {
		return nil, err
	}
	sources := make(map[string]bool, len(renames))
	for _, source := range renames {
		sources[source] = true
	}
	result := make([]FileChange, 0, len(status))
	for path, state := range status {
		if sources[path] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if state.Staging == git.Unmodified && state.Worktree == git.Unmodified {
			continue
		}
		item := FileChange{Kind: ChangeModified, OldPath: path, Path: path}
		switch {
		case state.Staging == git.Renamed || state.Worktree == git.Renamed:
			item.Kind, item.OldPath = ChangeRenamed, state.Extra
		case state.Worktree == git.Deleted:
			item.Kind, item.Path = ChangeDeleted, ""
		case state.Staging == git.Deleted && state.Worktree == git.Untracked:
			item.Kind = ChangeModified
		case state.Staging == git.Untracked || state.Worktree == git.Untracked:
			item.Kind, item.OldPath = ChangeUntracked, ""
			if headTree != nil {
				if _, entryErr := headTree.FindEntry(path); entryErr == nil {
					item.Kind, item.OldPath = ChangeModified, path
				} else if entryErr != object.ErrEntryNotFound && entryErr != object.ErrDirectoryNotFound {
					return nil, entryErr
				}
			}
		case state.Staging == git.Added:
			item.Kind, item.OldPath = ChangeAdded, ""
		case state.Staging == git.Deleted:
			item.Kind, item.Path = ChangeDeleted, ""
		}
		if source, ok := renames[path]; ok {
			if item.Kind == ChangeDeleted {
				item.OldPath = source
			} else {
				item.Kind, item.OldPath = ChangeRenamed, source
			}
		}
		result = append(result, item)
	}
	return result, nil
}
