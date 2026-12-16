package gitops

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestPartialCheckoutMaterializesSupportedFiles(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows partial checkout")
	}
	for _, invalid := range []string{"bad?name", "bad:name", "CON.txt", "another_valid.txt"} {
		t.Run(invalid, func(t *testing.T) {
			root := t.TempDir()
			repository, err := git.PlainInit(root, false)
			if err != nil {
				t.Fatal(err)
			}
			store := func(value plumbing.EncodedObject) plumbing.Hash {
				hash, err := repository.Storer.SetEncodedObject(value)
				if err != nil {
					t.Fatal(err)
				}
				return hash
			}
			blob := &plumbing.MemoryObject{}
			blob.SetType(plumbing.BlobObject)
			writer, _ := blob.Writer()
			_, _ = writer.Write([]byte("preserved content"))
			_ = writer.Close()
			blobHash := store(blob)
			tree := &object.Tree{Entries: []object.TreeEntry{{Name: invalid, Mode: filemode.Regular, Hash: blobHash}, {Name: "valid.txt", Mode: filemode.Regular, Hash: blobHash}}}
			treeObject := &plumbing.MemoryObject{}
			if err := tree.Encode(treeObject); err != nil {
				t.Fatal(err)
			}
			treeHash := store(treeObject)
			commit := &object.Commit{TreeHash: treeHash, Author: object.Signature{Name: "Test", Email: "test@example.invalid"}, Committer: object.Signature{Name: "Test", Email: "test@example.invalid"}}
			commitObject := &plumbing.MemoryObject{}
			if err := commit.Encode(commitObject); err != nil {
				t.Fatal(err)
			}
			commitHash := store(commitObject)
			skipped, err := materializePartialCheckout(context.Background(), repository, commitHash.String(), CloneRequest{Destination: root})
			wantSkipped := 1
			if invalid == "another_valid.txt" {
				wantSkipped = 0
			}
			if err != nil || len(skipped) != wantSkipped || wantSkipped > 0 && skipped[0] != invalid {
				t.Fatalf("skipped=%v err=%v", skipped, err)
			}
			content, err := os.ReadFile(filepath.Join(root, "valid.txt"))
			if err != nil || string(content) != "preserved content" {
				t.Fatalf("content=%q err=%v", content, err)
			}
			head, err := repository.Head()
			if err != nil || head.Hash() != commitHash {
				t.Fatalf("wrong checkout revision: %v %v", head, err)
			}
		})
	}
}

func TestUnsupportedWindowsPath(t *testing.T) {
	for _, path := range []string{"font/icon?tt=1.eot", "a/CON.txt", "a/trailing.", "a/file:stream"} {
		if !unsupportedWindowsPath(path) {
			t.Errorf("accepted %q", path)
		}
	}
	for _, path := range []string{"src/main.go", "font/icon.eot", "a/COM10.txt"} {
		if unsupportedWindowsPath(path) {
			t.Errorf("rejected %q", path)
		}
	}
}

func TestLivePartialCheckout(t *testing.T) {
	url := os.Getenv("GITOPS_PARTIAL_CHECKOUT_TEST_URL")
	if url == "" {
		t.Skip("opt-in live clone")
	}
	repository, err := ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{AllowedHosts: []string{repository.Host}, DiscoverSSHKeys: true, UseUserSSHKnownHosts: true})
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.Clone(context.Background(), CloneRequest{URL: url, Ref: "master", Destination: filepath.Join(t.TempDir(), "checkout"), AllowPartialCheckout: true, Timeout: 5 * time.Minute})
	if err != nil {
		for cause := err; cause != nil; {
			operation, ok := cause.(*OperationError)
			if !ok {
				t.Fatal(cause)
			}
			cause = operation.Cause
		}
		t.Fatal(err)
	}
	if !result.Incomplete || len(result.SkippedPaths) == 0 {
		t.Fatal("expected explicit incomplete result")
	}
	t.Logf("commit=%s skipped=%d size=%d", result.Commit, len(result.SkippedPaths), result.SizeBytes)
}
