package gitops

import (
	"io/fs"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestWindowsUnsupportedCheckoutPathDiagnostic(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows filesystem diagnostic")
	}
	err := &fs.PathError{Op: "CreateFile", Path: "private?file.eot", Err: syscall.Errno(123)}
	diagnostic := diagnosticForError(err, "clone", Repository{}, "master", time.Minute, time.Second)
	if diagnostic.Code != "git_checkout_path_unsupported" || diagnostic.Phase != "checkout" || diagnostic.Retryable {
		t.Fatalf("unexpected diagnostic: %+v", diagnostic)
	}
	control := diagnosticForError(&fs.PathError{Op: "CreateFile", Err: fs.ErrPermission}, "clone", Repository{}, "", time.Minute, 0)
	if control.Code == diagnostic.Code {
		t.Fatal("permission error classified as unsupported path")
	}
}
