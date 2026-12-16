package gitops

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type transferTestWriter struct {
	io.Writer
	closeErr error
}

func (w transferTestWriter) Close() error { return w.closeErr }

func TestCloneTransferReportsActualBytesAndIndex(t *testing.T) {
	var events []OperationEvent
	now := time.Now().Add(-2 * time.Second)
	w := &cloneTransferWriter{WriteCloser: transferTestWriter{Writer: io.Discard}, started: now, last: now, request: CloneRequest{OnEvent: func(e OperationEvent) { events = append(events, e) }}}
	if n, err := w.Write([]byte("pack-data")); n != 9 || err != nil {
		t.Fatal(n, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if len(events) < 3 || events[0].BytesReceived != 9 || events[0].BytesPerSecond <= 0 || events[len(events)-1].Phase != "finalizing_pack_index" {
		t.Fatalf("wrong events: %+v", events)
	}
}

func TestCloneTransferPreservesIndexFailure(t *testing.T) {
	want := errors.New("index failure")
	w := &cloneTransferWriter{WriteCloser: transferTestWriter{Writer: io.Discard, closeErr: want}, started: time.Now()}
	if err := w.Close(); !errors.Is(err, want) {
		t.Fatalf("index error lost: %v", err)
	}
}

func TestDefaultCloneOnlyFetchesDefaultBranch(t *testing.T) {
	remote := createBareFixture(t)
	destination := filepath.Join(t.TempDir(), "clone")
	_, err := (goGitEngine{}).Clone(context.Background(), Repository{URL: remote, Host: "local.test", Transport: "https"}, CloneRequest{Destination: destination}, Credential{}, time.Minute, "")
	if err != nil {
		t.Fatal(err)
	}
	refs := string(runGitOutput(t, "-C", destination, "for-each-ref", "--format=%(refname)", "refs/remotes/origin"))
	if strings.Contains(refs, "feature") || len(strings.Fields(refs)) != 1 {
		t.Fatalf("unexpected refs: %s", refs)
	}
	commit := strings.TrimSpace(string(runGitOutput(t, "-C", destination, "rev-parse", "HEAD")))
	pinned := filepath.Join(t.TempDir(), "pinned")
	_, err = (goGitEngine{}).Clone(context.Background(), Repository{URL: remote, Host: "local.test", Transport: "https"}, CloneRequest{Destination: pinned, Commit: commit}, Credential{}, time.Minute, "")
	if err != nil {
		t.Fatal(err)
	}
	refs = string(runGitOutput(t, "-C", pinned, "for-each-ref", "--format=%(refname)", "refs/remotes/origin"))
	if len(strings.Fields(refs)) != 1 {
		t.Fatalf("pinned tip fetched extra branches: %s", refs)
	}
}
