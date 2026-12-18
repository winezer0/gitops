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
	now := time.Now().Add(-4 * time.Second)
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

func TestCloneProgressInterval(t *testing.T) {
	for _, test := range []struct {
		name              string
		interval, lastAgo time.Duration
		want              int
	}{
		{"default suppresses early update", 0, time.Second, 0},
		{"default emits after three seconds", 0, 4 * time.Second, 1},
		{"custom interval is respected", 10 * time.Second, 4 * time.Second, 0},
		{"custom interval emits when due", time.Second, 2 * time.Second, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			count := 0
			now := time.Now()
			w := &cloneTransferWriter{WriteCloser: transferTestWriter{Writer: io.Discard}, started: now, last: now.Add(-test.lastAgo), interval: test.interval, request: CloneRequest{OnEvent: func(OperationEvent) { count++ }}}
			if _, err := w.Write([]byte("pack")); err != nil {
				t.Fatal(err)
			}
			if count != test.want {
				t.Fatalf("updates=%d want=%d", count, test.want)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if count != test.want+2 {
				t.Fatalf("final and phase notifications were delayed: %d", count)
			}
		})
	}
	if _, err := NewClient(Config{CloneProgressInterval: -time.Second}); err == nil {
		t.Fatal("negative interval accepted")
	}
}

type indexWaitWriter struct {
	io.Writer
	release <-chan struct{}
}

func (w indexWaitWriter) Close() error { <-w.release; return nil }

func TestIndexProgressUsesConfiguredIntervalAndStopsOnClose(t *testing.T) {
	events := make(chan OperationEvent, 32)
	release := make(chan struct{})
	done := make(chan error, 1)
	w := &cloneTransferWriter{WriteCloser: indexWaitWriter{Writer: io.Discard, release: release}, started: time.Now(), interval: 10 * time.Millisecond, request: CloneRequest{OnEvent: func(e OperationEvent) { events <- e }}}
	go func() { done <- w.Close() }()
	defer close(release)
	for i := 0; i < 3; i++ {
		select {
		case event := <-events:
			if i > 0 && event.Phase != clonePhaseFinalizingIndex {
				t.Fatalf("unexpected phase %s", event.Phase)
			}
		case <-time.After(time.Second):
			t.Fatal("custom interval did not produce index heartbeat")
		}
	}
	// Let the underlying Close finish and check that its heartbeat joined.
	release <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("close did not join heartbeat")
	}
	for len(events) > 0 {
		<-events
	}
	select {
	case <-events:
		t.Fatal("progress emitted after Close returned")
	case <-time.After(30 * time.Millisecond):
	}
}

func TestDefaultCloneOnlyFetchesDefaultBranch(t *testing.T) {
	remote := createBareFixture(t)
	destination := filepath.Join(t.TempDir(), "clone")
	_, err := (goGitEngine{}).Clone(context.Background(), Repository{URL: remote, Host: "local.test", Transport: "https"}, CloneRequest{Destination: destination}, Credential{}, time.Minute, directProxyPolicy())
	if err != nil {
		t.Fatal(err)
	}
	refs := string(runGitOutput(t, "-C", destination, "for-each-ref", "--format=%(refname)", "refs/remotes/origin"))
	if strings.Contains(refs, "feature") || len(strings.Fields(refs)) != 1 {
		t.Fatalf("unexpected refs: %s", refs)
	}
	commit := strings.TrimSpace(string(runGitOutput(t, "-C", destination, "rev-parse", "HEAD")))
	pinned := filepath.Join(t.TempDir(), "pinned")
	_, err = (goGitEngine{}).Clone(context.Background(), Repository{URL: remote, Host: "local.test", Transport: "https"}, CloneRequest{Destination: pinned, Commit: commit}, Credential{}, time.Minute, directProxyPolicy())
	if err != nil {
		t.Fatal(err)
	}
	refs = string(runGitOutput(t, "-C", pinned, "for-each-ref", "--format=%(refname)", "refs/remotes/origin"))
	if len(strings.Fields(refs)) != 1 {
		t.Fatalf("pinned tip fetched extra branches: %s", refs)
	}
}
