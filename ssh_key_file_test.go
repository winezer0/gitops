package gitops

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSSHKeyFileBoundaryAndDiagnostics(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "key"), []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, path, allow, code string }{
		{"inside", filepath.Join(root, "key"), root, ""},
		{"unrestricted", outside, "", ""},
		{"outside", outside, root, "git_ssh_key_path_unsafe"},
		{"missing", filepath.Join(root, "absent"), root, "git_ssh_key_file_missing"},
		{"directory", root, "", "git_ssh_key_file_type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readSSHPrivateKey(tc.path, tc.allow)
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var op *OperationError
			if !errors.As(err, &op) || op.Diagnostic.Code != tc.code || op.Retryable || op.Kind == ErrorNotFound {
				t.Fatalf("wrong diagnostic: %v", err)
			}
			if strings.Contains(op.Diagnostic.Message, root) {
				t.Fatal("path leaked")
			}
		})
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Log("symlink privilege unavailable:", err)
	} else {
		if _, err := readSSHPrivateKey(filepath.Join(root, "link"), root); err == nil {
			t.Fatal("symlink escape allowed")
		}
	}
}

func TestSSHKeyPermissionDiagnosticIsSafe(t *testing.T) {
	err := sshKeyReadError(&os.PathError{Op: "open", Path: "private-user-home/key", Err: os.ErrPermission}, true)
	d := attemptDiagnostic(err)
	if d.Code != "git_ssh_key_file_denied" || strings.Contains(d.Message, "private-user-home") {
		t.Fatalf("unsafe permission diagnosis: %+v", d)
	}
}

func TestSSHKeyRootRejectsWindowsJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows junction test")
	}
	root := t.TempDir()
	outside := t.TempDir()
	key := filepath.Join(outside, "key")
	if err := os.WriteFile(key, []byte("outside key"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "junction")
	if output, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Skipf("junction creation unavailable: %v %s", err, output)
	}
	_, err := readSSHPrivateKey(filepath.Join(link, "key"), root)
	var operation *OperationError
	if !errors.As(err, &operation) || operation.Diagnostic.Code != "git_ssh_key_path_unsafe" {
		t.Fatalf("junction escape not diagnosed: %v", err)
	}
}
