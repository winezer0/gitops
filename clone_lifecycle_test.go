package gitops

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v5/helper/chroot"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing/cache"
	gitfilesystem "github.com/go-git/go-git/v5/storage/filesystem"
)

// TestWorkspaceRenamePolicy verifies bounded retries, cancellation and permanent errors.
func TestWorkspaceRenamePolicy(t *testing.T) {
	for _, test := range []struct {
		name     string
		cause    error
		failures int
		cancel   bool
	}{
		{"success", nil, 0, false},
		{"access denied recovers", windowsAccessDenied, 2, false},
		{"sharing violation recovers", windowsSharingViolation, 1, false},
		{"lock violation exhausted", windowsLockViolation, workspaceFileAttempts, false},
		{"permanent failure", os.ErrNotExist, 1, false},
		{"cancelled during retry", windowsSharingViolation, 1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			cause := &os.LinkError{Op: "rename", Old: "from", New: "to", Err: test.cause}
			err := renameWorkspace(ctx, "from", "to", func(source, destination string) error {
				calls++
				if source != "from" || destination != "to" {
					t.Fatalf("rename paths = %q -> %q", source, destination)
				}
				if test.cancel {
					cancel()
				}
				if calls <= test.failures {
					return cause
				}
				return nil
			})
			wantCalls := 1
			wantErr := test.failures > 0
			if runtime.GOOS == "windows" && test.cause != os.ErrNotExist && test.failures > 0 {
				wantCalls = test.failures + 1
				wantErr = false
				if test.failures == workspaceFileAttempts {
					wantCalls = workspaceFileAttempts
					wantErr = true
				}
				if test.cancel {
					wantCalls = 1
					wantErr = true
				}
			}
			if calls != wantCalls || (err != nil) != wantErr {
				t.Fatalf("calls=%d error=%v, want calls=%d error=%t", calls, err, wantCalls, wantErr)
			}
			if wantErr && !errors.Is(err, cause) {
				t.Fatalf("original error lost: %v", err)
			}
			if test.cancel && runtime.GOOS == "windows" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := renameWorkspace(ctx, "from", "to", func(string, string) error { t.Fatal("rename called after cancellation"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled rename: %v", err)
	}
}

// TestPublishWorkspace verifies replacement, rollback and cancellation on real directories.
func TestPublishWorkspace(t *testing.T) {
	for _, mode := range []string{"create", "replace", "rollback", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			staging, destination := filepath.Join(root, "staging"), filepath.Join(root, "destination")
			if err := os.Mkdir(staging, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(staging, "marker"), []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			replace := mode != "create"
			if replace {
				if err := os.Mkdir(destination, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(destination, "marker"), []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "rollback" {
				staging = filepath.Join(root, "missing")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancel" {
				cancel()
			}
			err := publishWorkspace(ctx, staging, destination, replace, workspaceFilesystem{rename: os.Rename, removeAll: os.RemoveAll})
			want := "new"
			if mode == "rollback" || mode == "cancel" {
				want = "original"
				if err == nil {
					t.Fatal("publication unexpectedly succeeded")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			contents, readErr := os.ReadFile(filepath.Join(destination, "marker"))
			if readErr != nil || string(contents) != want {
				t.Fatalf("published marker=%q error=%v, want %q", contents, readErr, want)
			}
			backups, err := filepath.Glob(filepath.Join(root, ".destination.gitops-backup-*"))
			if err != nil || len(backups) != 0 {
				t.Fatalf("unexpected backups=%v error=%v", backups, err)
			}
		})
	}
}

func TestClientCloneCleansDestinationAfterRemoteFailure(t *testing.T) {
	certificate, certificatePEM := newLocalGitCertificate(t)
	server := newLocalGitTLSServer(t, certificate, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("WWW-Authenticate", `Basic realm="clone-cleanup"`)
		writer.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	disableHTTPProxyEnvironment(t)

	repositoryURL := server.URL + "/team/missing.git"
	repository, err := ParseURL(repositoryURL)
	if err != nil {
		t.Fatal("failed to parse test repository URL")
	}
	client, err := NewClient(Config{AllowedHosts: []string{repository.Host}, Timeout: 5 * time.Second, CABundle: certificatePEM})
	if err != nil {
		t.Fatal("failed to create test Git client")
	}
	destination := filepath.Join(t.TempDir(), "clone")
	_, err = client.Clone(context.Background(), CloneRequest{URL: repositoryURL, Ref: "main", Destination: destination})
	if ErrorCode(err) != string(ErrorAuthentication) {
		t.Fatalf("failed clone error code = %s, want %s", ErrorCode(err), ErrorAuthentication)
	}
	assertPathDoesNotExist(t, destination)
}

func TestClientClonePreservesExistingDestinationAfterFailure(t *testing.T) {
	certificate, certificatePEM := newLocalGitCertificate(t)
	server := newLocalGitTLSServer(t, certificate, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("WWW-Authenticate", `Basic realm="clone-rollback"`)
		writer.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	disableHTTPProxyEnvironment(t)

	repositoryURL := server.URL + "/team/private.git"
	repository, err := ParseURL(repositoryURL)
	if err != nil {
		t.Fatal("failed to parse test repository URL")
	}
	client, err := NewClient(Config{AllowedHosts: []string{repository.Host}, Timeout: 5 * time.Second, CABundle: certificatePEM})
	if err != nil {
		t.Fatal("failed to create test Git client")
	}
	destination := filepath.Join(t.TempDir(), "clone")
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatal("failed to prepare existing workspace")
	}
	marker := filepath.Join(destination, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal("failed to prepare existing workspace marker")
	}
	_, err = client.Clone(context.Background(), CloneRequest{
		URL: repositoryURL, Ref: "main", Destination: destination, ReplaceExisting: true,
	})
	if ErrorCode(err) != string(ErrorAuthentication) {
		t.Fatalf("failed replacement error code = %s, want %s", ErrorCode(err), ErrorAuthentication)
	}
	contents, readErr := os.ReadFile(marker)
	if readErr != nil || string(contents) != "keep" {
		t.Fatalf("existing workspace marker was not preserved: %v", readErr)
	}
}

func TestClientCloneCleansDestinationOnCancellation(t *testing.T) {
	server, requestStarted, certificatePEM := newBlockingLocalGitServer(t)
	defer server.Close()
	repositoryURL := server.URL + "/team/private.git"
	repository, err := ParseURL(repositoryURL)
	if err != nil {
		t.Fatal("failed to parse test repository URL")
	}
	client, err := NewClient(Config{AllowedHosts: []string{repository.Host}, Timeout: 10 * time.Second, CABundle: certificatePEM})
	if err != nil {
		t.Fatal("failed to create test Git client")
	}
	destination := filepath.Join(t.TempDir(), "clone")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cloneResult := make(chan error, 1)
	go func() {
		_, cloneErr := client.Clone(ctx, CloneRequest{URL: repositoryURL, Ref: "main", Destination: destination})
		cloneResult <- cloneErr
	}()
	waitForLocalGitRequest(t, requestStarted)
	cancel()
	select {
	case err := <-cloneResult:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled clone error = %s, want canceled", ErrorCode(err))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("clone did not stop after context cancellation")
	}
	assertPathDoesNotExist(t, destination)
}

func TestClientCloneCleansDestinationAtSizeLimit(t *testing.T) {
	server, requestStarted, certificatePEM := newBlockingLocalGitServer(t)
	defer server.Close()
	repositoryURL := server.URL + "/team/private.git"
	repository, err := ParseURL(repositoryURL)
	if err != nil {
		t.Fatal("failed to parse test repository URL")
	}
	const maximumCloneBytes = 64 << 10
	client, err := NewClient(Config{AllowedHosts: []string{repository.Host}, Timeout: 10 * time.Second, MaxCloneBytes: maximumCloneBytes, CABundle: certificatePEM})
	if err != nil {
		t.Fatal("failed to create test Git client")
	}
	destination := filepath.Join(t.TempDir(), "clone")
	cloneResult := make(chan error, 1)
	go func() {
		_, cloneErr := client.Clone(context.Background(), CloneRequest{URL: repositoryURL, Ref: "main", Destination: destination})
		cloneResult <- cloneErr
	}()
	waitForLocalGitRequest(t, requestStarted)
	oversizedObject := make([]byte, maximumCloneBytes+1)
	stagingPattern := "." + filepath.Base(destination) + ".gitops-stage-"
	entries, err := os.ReadDir(filepath.Dir(destination))
	if err != nil {
		t.Fatal("failed to inspect staging directory")
	}
	var staging string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), stagingPattern) {
			staging = filepath.Join(filepath.Dir(destination), entry.Name())
			break
		}
	}
	if staging == "" {
		t.Fatal("clone staging directory was not created")
	}
	if err := os.WriteFile(filepath.Join(staging, "materialized-object"), oversizedObject, 0o600); err != nil {
		t.Fatal("failed to materialize test clone data")
	}
	select {
	case err := <-cloneResult:
		if !errors.Is(err, ErrCloneSizeLimit) {
			t.Fatalf("size-limited clone error = %s, want resource_limit", ErrorCode(err))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("clone did not stop after crossing the size limit")
	}
	assertPathDoesNotExist(t, destination)
}

func TestClientCloneCleansDestinationForInvalidRef(t *testing.T) {
	client, err := NewClient(Config{})
	if err != nil {
		t.Fatal("failed to create test Git client")
	}
	destination := filepath.Join(t.TempDir(), "clone")
	_, err = client.Clone(context.Background(), CloneRequest{
		URL: "https://git.example.test/team/repo.git", Ref: "-invalid", Destination: destination,
	})
	if ErrorCode(err) != string(ErrorInvalidRef) {
		t.Fatalf("invalid ref error code = %s, want %s", ErrorCode(err), ErrorInvalidRef)
	}
	assertPathDoesNotExist(t, destination)
}

func newBlockingLocalGitServer(t *testing.T) (*httptest.Server, <-chan struct{}, []byte) {
	t.Helper()
	certificate, certificatePEM := newLocalGitCertificate(t)
	requestStarted := make(chan struct{}, 1)
	server := newLocalGitTLSServer(t, certificate, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		select {
		case requestStarted <- struct{}{}:
		default:
		}
		<-request.Context().Done()
	}))
	disableHTTPProxyEnvironment(t)
	return server, requestStarted, certificatePEM
}

func waitForLocalGitRequest(t *testing.T, requestStarted <-chan struct{}) {
	t.Helper()
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("Git client did not reach the local test server")
	}
}

func assertPathDoesNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clone path still exists or could not be checked: %v", err)
	}
}

// TestCloneResourcesReleaseBrokenPack exercises the dependency's actual failed
// index-close path, then deletes files before the test process exits.
func TestCloneResourcesReleaseBrokenPack(t *testing.T) {
	for _, payload := range []string{"invalid pack bytes", "PACK\x00\x00\x00\x02\x00\x00\x00\x01"} {
		t.Run(payload[:4], func(t *testing.T) {
			root := t.TempDir()
			fs, err := newCloneStatCacheBasic(osfs.Default, root)
			if err != nil {
				t.Fatal(err)
			}
			defer fs.owner.Close()
			storage := gitfilesystem.NewStorage(chroot.New(fs, fs.root), cache.NewObjectLRUDefault())
			writer, err := storage.PackfileWriter()
			if err != nil {
				t.Fatal(err)
			}
			_, writeErr := writer.Write([]byte(payload))
			closeErr := writer.Close()
			if writeErr == nil && closeErr == nil {
				t.Fatal("corrupt pack unexpectedly accepted")
			}
			if err := fs.owner.Close(); err != nil {
				t.Fatal(err)
			}
			fs.owner.mu.Lock()
			remaining := len(fs.owner.files)
			fs.owner.mu.Unlock()
			if remaining != 0 {
				t.Fatalf("open files: %d", remaining)
			}
			renamed := root + "-released"
			if err := os.Rename(root, renamed); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(renamed); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCleanupDiagnosticPreservesPrimary(t *testing.T) {
	primary := context.DeadlineExceeded
	cleanup := &os.PathError{Op: "remove", Path: "staging/pack", Err: windowsSharingViolation}
	err := &workspaceCleanupFailure{primary: primary, cleanup: cleanup}
	diagnostic := diagnosticForError(err, clonePhaseTransfer, Repository{}, "", time.Second, time.Second)
	if diagnostic.Code != "git_probe_timeout" || diagnostic.Phase != clonePhaseTransfer || !diagnostic.Retryable || !strings.Contains(diagnostic.Message, "Cleanup warning:") || !strings.Contains(diagnostic.Message, "staging/pack") {
		t.Fatalf("primary diagnostic lost: %+v", diagnostic)
	}
	if errorKind(err) != ErrorTimeout || !errors.Is(err, primary) || !errors.Is(err, cleanup) {
		t.Fatal("error causes lost")
	}
}

func TestClonePhaseCancellationReleasesFiles(t *testing.T) {
	remote := createBareFixture(t)
	repository := Repository{URL: remote, Host: "local.test", Transport: TransportHTTPS}
	for _, phase := range []string{clonePhaseTransfer, clonePhaseCheckout} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			destination := filepath.Join(t.TempDir(), "clone")
			_, err := (goGitEngine{}).Clone(ctx, repository, CloneRequest{Destination: destination, OnEvent: func(event OperationEvent) {
				if event.Phase == phase {
					cancel()
				}
			}}, Credential{}, time.Second, directProxyPolicy())
			var operation *OperationError
			if !errors.Is(err, context.Canceled) || !errors.As(err, &operation) || operation.Diagnostic.Phase != phase {
				t.Fatalf("wrong cancellation: %v", err)
			}
			renamed := destination + "-released"
			if err := os.Rename(destination, renamed); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(renamed); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCloneReportsParentDeadlineBudget(t *testing.T) {
	server, _, ca := newBlockingLocalGitServer(t)
	defer server.Close()
	client, err := NewClient(Config{Timeout: time.Second, CABundle: ca})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = client.Clone(ctx, CloneRequest{URL: server.URL + "/repo.git", Destination: filepath.Join(t.TempDir(), "clone")})
	var operation *OperationError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &operation) || operation.Diagnostic.Timeout > 100*time.Millisecond || operation.Diagnostic.Timeout <= 0 {
		t.Fatalf("parent budget lost: %v", err)
	}
}

func TestCloneOwnedFileCancellationAndClose(t *testing.T) {
	root := t.TempDir()
	fs, err := newCloneStatCacheBasic(osfs.Default, root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	fs.owner.ctx = ctx
	// The filesystem canonicalizes root; use the same path spelling as its boundary check.
	file, err := fs.Create(filepath.Join(fs.root, "file"))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	for _, op := range []func() error{
		func() error { _, err := file.Write([]byte("data")); return err },
		func() error { _, err := file.Read(make([]byte, 1)); return err },
		func() error { _, err := file.ReadAt(make([]byte, 1), 0); return err },
	} {
		if err := op(); !errors.Is(err, context.Canceled) {
			t.Fatalf("IO ignored cancellation: %v", err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fs.owner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("duplicate close: %v", err)
	}
}
