package gitops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestPublicationFailureBoundaries injects failures around real backup and restore operations.
func TestPublicationFailureBoundaries(t *testing.T) {
	for _, mode := range []string{"backup", "publication", "cancel_after_backup", "restore", "backup_cleanup"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			staging, destination := filepath.Join(root, "stage"), filepath.Join(root, "destination")
			for path, content := range map[string]string{staging: "new", destination: "original"} {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "marker"), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			publicationErr, restoreErr, cleanupErr := errors.New("publication failed"), errors.New("restore failed"), errors.New("cleanup failed")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			backup := ""
			restored := false
			files := workspaceFilesystem{
				rename: func(source, target string) error {
					if source == destination {
						backup = target
						if mode == "backup" {
							return publicationErr
						}
						if err := os.Rename(source, target); err != nil {
							return err
						}
						if mode == "cancel_after_backup" {
							cancel()
						}
						return nil
					}
					if source == staging {
						if mode == "publication" || mode == "restore" {
							return publicationErr
						}
						return os.Rename(source, target)
					}
					restored = true
					if mode == "restore" {
						return restoreErr
					}
					return os.Rename(source, target)
				},
				removeAll: func(path string) error {
					if mode == "backup_cleanup" {
						return cleanupErr
					}
					return os.RemoveAll(path)
				},
			}
			err := publishWorkspace(ctx, staging, destination, true, files)
			if err == nil {
				t.Fatal("publication unexpectedly succeeded")
			}
			want := "original"
			switch mode {
			case "cancel_after_backup":
				if !errors.Is(err, context.Canceled) || !restored {
					t.Fatalf("cancelled transaction did not restore: %v", err)
				}
			case "restore":
				wantError := fmt.Sprintf("publish staged workspace: %s\noriginal workspace remains at %q: %s", publicationErr, backup, restoreErr)
				if !errors.Is(err, publicationErr) || !errors.Is(err, restoreErr) || err.Error() != wantError {
					t.Fatalf("double failure lost causes or backup location: %v", err)
				}
				if _, statErr := os.Stat(destination); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("unexpected destination: %v", statErr)
				}
				destination = backup
			case "backup_cleanup":
				want = "new"
				if !errors.Is(err, cleanupErr) {
					t.Fatalf("cleanup cause lost: %v", err)
				}
				contents, readErr := os.ReadFile(filepath.Join(backup, "marker"))
				if readErr != nil || string(contents) != "original" {
					t.Fatalf("backup content=%q error=%v", contents, readErr)
				}
			default:
				if !errors.Is(err, publicationErr) {
					t.Fatalf("publication cause lost: %v", err)
				}
			}
			contents, readErr := os.ReadFile(filepath.Join(destination, "marker"))
			if readErr != nil || string(contents) != want {
				t.Fatalf("destination content=%q error=%v want=%q", contents, readErr, want)
			}
			if mode != "restore" && mode != "backup_cleanup" {
				if _, statErr := os.Stat(backup); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("unexpected remaining backup: %v", statErr)
				}
			}
		})
	}
}

// TestCleanupWorkspace verifies bounded cleanup and preservation of the primary error.
func TestCleanupWorkspace(t *testing.T) {
	for _, mode := range []string{"success", "primary_error", "cleanup_error", "both_errors", "transient", "exhausted"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "staging")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			var primary error
			if mode == "primary_error" || mode == "both_errors" {
				primary = context.Canceled
			}
			cleanupCause := errors.New("local cleanup failure")
			failures := 0
			switch mode {
			case "cleanup_error", "both_errors":
				failures = 1
			case "transient":
				failures = 2
				cleanupCause = windowsSharingViolation
			case "exhausted":
				failures = workspaceFileAttempts
				cleanupCause = windowsLockViolation
			}
			localErr := &os.PathError{Op: "remove", Path: path, Err: cleanupCause}
			calls := 0
			err := cleanupWorkspace(path, primary, func(got string) error {
				if got != path {
					t.Fatalf("cleanup path=%q want=%q", got, path)
				}
				calls++
				if calls <= failures {
					return localErr
				}
				return os.RemoveAll(got)
			})
			wantFailure := failures > 0
			wantCalls := 1
			if runtime.GOOS == "windows" && mode == "transient" {
				wantFailure = false
				wantCalls = 3
			}
			if runtime.GOOS == "windows" && mode == "exhausted" {
				wantCalls = workspaceFileAttempts
			}
			if calls != wantCalls {
				t.Fatalf("cleanup calls=%d want=%d", calls, wantCalls)
			}
			if primary != nil && !errors.Is(err, primary) {
				t.Fatalf("primary cause lost: %v", err)
			}
			if wantFailure {
				if !errors.Is(err, localErr) {
					t.Fatalf("cleanup cause lost: %v", err)
				}
				public := operationError(err)
				wantPublic := string(ErrorInternal)
				if primary != nil {
					wantPublic = primary.Error() + "\n" + wantPublic
				}
				if public.Error() != wantPublic {
					t.Fatalf("public error=%q want=%q", public.Error(), wantPublic)
				}
				if info, statErr := os.Stat(path); statErr != nil || !info.IsDir() {
					t.Fatalf("failed cleanup did not retain staging directory: %v", statErr)
				}
			} else {
				if err != primary {
					t.Fatalf("cleanup error=%v want=%v", err, primary)
				}
				if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("staging still exists: %v", statErr)
				}
			}
		})
	}
}
