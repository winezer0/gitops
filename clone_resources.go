package gitops

import (
	"context"
	"errors"
	"sync"

	"github.com/go-git/go-billy/v5"
)

// cloneFileOwner owns files until the synchronous engine operation has returned.
// This includes files abandoned by a dependency's failed pack-index close path.
type cloneFileOwner struct {
	ctx   context.Context
	mu    sync.Mutex
	files map[*cloneOwnedFile]struct{}
}

type cloneOwnedFile struct {
	billy.File
	owner *cloneFileOwner
	once  sync.Once
	err   error
}

func (owner *cloneFileOwner) track(file billy.File, err error) (billy.File, error) {
	if err != nil {
		return file, err
	}
	owned := &cloneOwnedFile{File: file, owner: owner}
	owner.mu.Lock()
	if owner.files == nil {
		owner.files = make(map[*cloneOwnedFile]struct{})
	}
	owner.files[owned] = struct{}{}
	owner.mu.Unlock()
	return owned, nil
}

func (file *cloneOwnedFile) Close() error {
	file.once.Do(func() {
		file.err = file.File.Close()
		file.owner.mu.Lock()
		delete(file.owner.files, file)
		file.owner.mu.Unlock()
	})
	return file.err
}

func (owner *cloneFileOwner) Close() error {
	owner.mu.Lock()
	files := make([]*cloneOwnedFile, 0, len(owner.files))
	for file := range owner.files {
		files = append(files, file)
	}
	owner.mu.Unlock()
	var result error
	for _, file := range files {
		result = errors.Join(result, file.Close())
	}
	return result
}

const (
	messageCleanupWarning   = " Cleanup warning: "
	messageOperationTimeout = "Git operation exceeded its total time limit (phase: %s, limit: %s)."
	clonePhaseTransfer      = "fetch_and_index"
	clonePhaseCheckout      = "checkout"
	clonePhaseValidation    = "workspace_validation"
	clonePhasePublish       = "workspace_publish"
)

func emitClonePhase(request CloneRequest, phase string) {
	emitProgress(request.OnEvent, OperationEvent{Kind: EventProgress, Operation: "clone", Phase: phase})
}

// Read and Write make local pack decoding and checkout observe cancellation,
// not only network requests. Close always remains available after cancellation.
func (file *cloneOwnedFile) Read(buffer []byte) (int, error) {
	if file.owner.ctx != nil {
		if err := file.owner.ctx.Err(); err != nil {
			return 0, err
		}
	}
	return file.File.Read(buffer)
}
func (file *cloneOwnedFile) Write(buffer []byte) (int, error) {
	if file.owner.ctx != nil {
		if err := file.owner.ctx.Err(); err != nil {
			return 0, err
		}
	}
	return file.File.Write(buffer)
}

func (file *cloneOwnedFile) ReadAt(buffer []byte, offset int64) (int, error) {
	if file.owner.ctx != nil {
		if err := file.owner.ctx.Err(); err != nil {
			return 0, err
		}
	}
	return file.File.ReadAt(buffer, offset)
}
