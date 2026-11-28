package gitops

import (
	"context"
	"sort"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// stagedRenames uses the same engine rename detector as committed tree differences.
func stagedRenames(ctx context.Context, repository *git.Repository, status git.Status, tree *object.Tree) (map[string]string, error) {
	result := make(map[string]string)
	if tree == nil {
		return result, nil
	}
	index, err := repository.Storer.Index()
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(status))
	for path := range status {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	changes := make(object.Changes, 0)
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch status[path].Staging {
		case git.Deleted:
			entry, err := tree.FindEntry(path)
			if err != nil {
				return nil, err
			}
			changes = append(changes, &object.Change{From: object.ChangeEntry{Name: path, Tree: tree, TreeEntry: *entry}})
		case git.Added:
			entry, err := index.Entry(path)
			if err != nil {
				return nil, err
			}
			changes = append(changes, &object.Change{To: object.ChangeEntry{Name: path, Tree: tree, TreeEntry: object.TreeEntry{Name: path, Mode: entry.Mode, Hash: entry.Hash}}})
		}
	}
	detected, err := object.DetectRenames(changes, object.DefaultDiffTreeOptions)
	if err != nil {
		return nil, err
	}
	for _, change := range detected {
		if change.From.Name != "" && change.To.Name != "" {
			result[change.To.Name] = change.From.Name
		}
	}
	return result, ctx.Err()
}
