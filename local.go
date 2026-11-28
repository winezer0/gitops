package gitops

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

var (
	// ErrInvalidLocalRequest reports an invalid local operation request.
	ErrInvalidLocalRequest = errors.New("invalid local Git operation request")
	// ErrRepositoryNotFound reports a path outside any local repository.
	ErrRepositoryNotFound = errors.New("local Git repository not found")
)

// localContext validates local operation inputs and applies the client timeout.
func (client *Client) localContext(ctx context.Context, request LocalRequest) (context.Context, context.CancelFunc, error) {
	if strings.TrimSpace(request.Path) == "" || request.Timeout < 0 {
		return nil, nil, ErrInvalidLocalRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, client.requestTimeout(request.Timeout))
	return ctx, cancel, nil
}

// openLocalRepository locates repositories from subdirectories, including linked worktrees.
func openLocalRepository(path string) (*git.Repository, string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, "", err
	}
	repository, err := git.PlainOpenWithOptions(absolute, &git.PlainOpenOptions{EnableDotGitCommonDir: true})
	if errors.Is(err, git.ErrRepositoryNotExists) {
		repository, err = git.PlainOpenWithOptions(absolute, &git.PlainOpenOptions{DetectDotGit: true, EnableDotGitCommonDir: true})
	}
	if err != nil {
		if errors.Is(err, git.ErrRepositoryNotExists) {
			return nil, "", fmt.Errorf("%w: %w", ErrRepositoryNotFound, err)
		}
		return nil, "", err
	}
	worktree, err := repository.Worktree()
	if errors.Is(err, git.ErrIsBareRepository) {
		return repository, absolute, nil
	}
	if err != nil {
		return nil, "", err
	}
	return repository, filepath.Clean(worktree.Filesystem.Root()), nil
}

// resolveLocalCommit resolves references to commit objects, including annotated tags.
func resolveLocalCommit(repository *git.Repository, ref string) (*object.Commit, error) {
	if ref == "" {
		ref = "HEAD"
	}
	if strings.TrimSpace(ref) != ref || strings.HasPrefix(ref, "-") {
		return nil, ErrInvalidReference
	}
	hash, err := repository.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidReference, err)
	}
	commit, err := repository.CommitObject(*hash)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidReference, err)
	}
	return commit, nil
}

// InspectRepository reports repository identity without reading or modifying worktree contents.
func (client *Client) InspectRepository(ctx context.Context, request LocalRequest) (RepositoryState, error) {
	ctx, cancel, err := client.localContext(ctx, request)
	if err != nil {
		return RepositoryState{}, operationError(err)
	}
	defer cancel()
	repository, root, err := openLocalRepository(request.Path)
	if err != nil {
		return RepositoryState{}, operationError(err)
	}
	config, err := repository.Config()
	if err != nil {
		return RepositoryState{}, operationError(err)
	}
	result := RepositoryState{Path: root, Bare: config.Core.IsBare}
	head, err := repository.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		result.Empty = true
		symbolic, refErr := repository.Reference(plumbing.HEAD, false)
		if refErr == nil {
			result.Branch = symbolic.Target().Short()
		}
		return result, operationError(ctx.Err())
	}
	if err != nil {
		return RepositoryState{}, operationError(err)
	}
	result.Commit = head.Hash().String()
	if head.Name().IsBranch() {
		result.Branch = head.Name().Short()
	}
	return result, operationError(ctx.Err())
}

// ResolveCommit resolves a local commit and its ordered parents without fetching.
func (client *Client) ResolveCommit(ctx context.Context, request ResolveCommitRequest) (CommitResult, error) {
	ctx, cancel, err := client.localContext(ctx, LocalRequest{Path: request.Path, Timeout: request.Timeout})
	if err != nil {
		return CommitResult{}, operationError(err)
	}
	defer cancel()
	repository, _, err := openLocalRepository(request.Path)
	if err != nil {
		return CommitResult{}, operationError(err)
	}
	commit, err := resolveLocalCommit(repository, request.Ref)
	if err != nil {
		return CommitResult{}, operationError(err)
	}
	result := CommitResult{Commit: commit.Hash.String(), Parents: make([]string, len(commit.ParentHashes))}
	for i, parent := range commit.ParentHashes {
		result.Parents[i] = parent.String()
	}
	return result, operationError(ctx.Err())
}

// localHeadTree returns nil for an unborn HEAD and preserves corrupt-object failures.
func localHeadTree(repository *git.Repository) (*object.Tree, error) {
	head, err := repository.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	commit, err := repository.CommitObject(head.Hash())
	if err != nil {
		return nil, err
	}
	return commit.Tree()
}
