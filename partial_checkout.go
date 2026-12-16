package gitops

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// materializePartialCheckout exports the selected tree without claiming a clean
// Git index. Only platform-incompatible paths are omitted; IO errors remain fatal.
func materializePartialCheckout(ctx context.Context, repository *git.Repository, commit string, request CloneRequest) ([]string, error) {
	if len(request.SparsePaths) != 0 || request.RecurseSubmodules {
		return nil, ErrUnsupported
	}
	revision, err := repository.CommitObject(plumbing.NewHash(commit))
	if err != nil {
		return nil, err
	}
	tree, err := revision.Tree()
	if err != nil {
		return nil, err
	}
	files := tree.Files()
	defer files.Close()
	var skipped []string
	err = files.ForEach(func(file *object.File) error {
		if !fs.ValidPath(file.Name) {
			return ErrInvalidLocalRequest
		}
		for _, part := range strings.Split(file.Name, "/") {
			if strings.EqualFold(part, ".git") {
				return ErrInvalidLocalRequest
			}
		}
		if runtime.GOOS == "windows" && unsupportedWindowsPath(file.Name) {
			skipped = append(skipped, file.Name)
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	if len(skipped) == 0 {
		worktree, err := repository.Worktree()
		if err != nil {
			return nil, err
		}
		return nil, worktree.Checkout(&git.CheckoutOptions{Hash: revision.Hash, Force: true})
	}
	files = tree.Files()
	defer files.Close()
	err = files.ForEach(func(file *object.File) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		local := filepath.FromSlash(file.Name)
		if strings.EqualFold(strings.Split(file.Name, "/")[0], ".git") {
			return ErrInvalidLocalRequest
		}
		if runtime.GOOS == "windows" && unsupportedWindowsPath(file.Name) {
			return nil
		}
		if !filepath.IsLocal(local) {
			return ErrInvalidLocalRequest
		}
		if file.Mode == filemode.Symlink {
			return ErrUnsupported
		}
		destination := filepath.Join(request.Destination, local)
		if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
			return err
		}
		reader, err := file.Reader()
		if err != nil {
			return err
		}
		defer reader.Close()
		mode := os.FileMode(0644)
		if file.Mode == filemode.Executable {
			mode = 0755
		}
		output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(output, reader)
		closeErr := output.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		return nil, err
	}
	if err := repository.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, revision.Hash)); err != nil {
		return nil, err
	}
	if len(skipped) > 0 && request.OnEvent != nil {
		diagnostic := Diagnostic{Code: "git_checkout_incomplete", Phase: "checkout", Message: fmt.Sprintf("Checkout is incomplete: %d Windows-incompatible paths were skipped.", len(skipped)), Recommendation: "Use Linux for a complete checkout."}
		request.OnEvent(OperationEvent{Kind: EventDiagnostic, Operation: "clone", Phase: "checkout", Diagnostic: &diagnostic})
	}
	return skipped, nil
}

func unsupportedWindowsPath(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if strings.ContainsAny(part, "<>:\"\\|?*") || strings.TrimRight(part, " .") != part {
			return true
		}
		for _, character := range part {
			if character < 32 {
				return true
			}
		}
		stem := strings.ToUpper(strings.SplitN(part, ".", 2)[0])
		if stem == "CON" || stem == "PRN" || stem == "AUX" || stem == "NUL" || len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9' {
			return true
		}
	}
	return false
}
