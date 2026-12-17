package gitops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Linux DirEntry.Info stats the path after ReadDir, exposing pack publication races.
func TestWorkspaceMonitorAllowsPackRenames(t *testing.T) {
	root := t.TempDir()
	packDirectory := filepath.Join(root, ".git", "objects", "pack")
	if err := os.MkdirAll(packDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	const packCount = 32
	for index := range packCount {
		path := filepath.Join(packDirectory, fmt.Sprintf("tmp_pack_%d", index))
		if err := os.WriteFile(path, []byte("pack fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	stop := make(chan struct{})
	var renamers sync.WaitGroup
	for index := range packCount {
		renamers.Add(1)
		go func() {
			defer renamers.Done()
			temporary := filepath.Join(packDirectory, fmt.Sprintf("tmp_pack_%d", index))
			published := filepath.Join(packDirectory, fmt.Sprintf("pack-%d.pack", index))
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := os.Rename(temporary, published); err != nil {
					t.Errorf("publish pack: %v", err)
					return
				}
				if err := os.Rename(published, temporary); err != nil {
					t.Errorf("prepare next publication: %v", err)
					return
				}
			}
		}()
	}
	defer func() { close(stop); renamers.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*workspaceSizeCheckInterval+100*time.Millisecond)
	defer cancel()
	canceledWhileMonitoring := false
	err := monitorWorkspaceSize(ctx, root, 1<<20, func() { canceledWhileMonitoring = ctx.Err() == nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("normal pack renames stopped workspace monitoring: %v", err)
	}
	if canceledWhileMonitoring {
		t.Fatal("normal pack renames canceled the clone")
	}
}
