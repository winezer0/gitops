package gitops

import (
	"context"
	"errors"
	"fmt"
	gitTransport "github.com/go-git/go-git/v5/plumbing/transport"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestNotFoundRequiresStructuredEvidence(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want ErrorKind
	}{
		{"object missing", errors.New("object not found"), ErrorInternal},
		{"reference missing", errors.New("reference not found"), ErrorInternal},
		{"plain repository text", errors.New("repository not found"), ErrorInternal},
		{"local file missing", &os.PathError{Op: "open", Path: "checkout/file", Err: os.ErrNotExist}, ErrorInternal},
		{"remote repository missing", fmt.Errorf("remote: %w", gitTransport.ErrRepositoryNotFound), ErrorNotFound},
		{"local repository missing", ErrRepositoryNotFound, ErrorNotFound},
		{"wrapped classification", &OperationError{Kind: ErrorNotFound, Cause: gitTransport.ErrRepositoryNotFound}, ErrorNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			kind, _ := classifyError(test.err)
			if kind != test.want {
				t.Fatalf("got %s want %s", kind, test.want)
			}
			diagnostic := diagnosticForError(operationError(test.err), "clone", Repository{}, "", time.Minute, 0)
			if test.want == ErrorNotFound && diagnostic.Code != "repository_not_found" {
				t.Fatalf("lost classified diagnostic: %+v", diagnostic)
			}
			if test.want != ErrorNotFound && diagnostic.Code == "repository_not_found" {
				t.Fatalf("false repository-not-found: %+v", diagnostic)
			}
		})
	}
}

func TestLiveStrictCheckoutErrorDetails(t *testing.T) {
	url := os.Getenv("GITOPS_STRICT_CHECKOUT_TEST_URL")
	if url == "" || runtime.GOOS != "windows" {
		t.Skip("opt-in strict Windows checkout")
	}
	repository, err := ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{AllowedHosts: []string{repository.Host}, DiscoverSSHKeys: true, UseUserSSHKnownHosts: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Clone(context.Background(), CloneRequest{URL: url, Destination: filepath.Join(t.TempDir(), "checkout"), Timeout: time.Minute})
	var operation *OperationError
	if !errors.As(err, &operation) || operation.Diagnostic == nil {
		t.Fatalf("missing diagnostic: %v", err)
	}
	diagnostic := operation.Diagnostic
	if diagnostic.Code != "git_checkout_path_unsupported" || diagnostic.Phase != "checkout" || !strings.Contains(diagnostic.Message, "iconfont?tt=") {
		t.Fatalf("missing specific path: %+v", diagnostic)
	}
	t.Logf("code=%s phase=%s message=%s", diagnostic.Code, diagnostic.Phase, diagnostic.Message)
}

func TestSafeErrorDetails(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{"path permission", &os.PathError{Op: "open", Path: "cache/file:name", Err: os.ErrPermission}, `open "cache/file:name": permission denied`},
		{"wrapped path", fmt.Errorf("outer: %w", &os.PathError{Op: "open", Path: "file?tt=1", Err: os.ErrNotExist}), `open "file?tt=1": file does not exist`},
		{"link", &os.LinkError{Op: "rename", Old: "old", New: "new", Err: os.ErrPermission}, `rename "old" -> "new": permission denied`},
		{"unknown secret", errors.New("remote said token=private-value"), ""},
		{"truncated pack", fmt.Errorf("pack decoding: %w", io.ErrUnexpectedEOF), "unexpected EOF"},
		{"unknown path cause", &os.PathError{Op: "open", Path: "file", Err: errors.New("secret payload")}, `open "file": underlying error details withheld`},
		{"dns", &net.DNSError{Name: "git.example.test", IsNotFound: true}, `DNS lookup "git.example.test": timeout=false not_found=true temporary=false`},
		{"url secret", &url.Error{Op: "Get", URL: "https://user:password@example.test/?token=private", Err: errors.New("secret payload")}, `Get: underlying error details withheld`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := safeErrorDetails(test.err); got != test.want {
				t.Fatalf("got %q want %q", got, test.want)
			}
		})
	}
}

func TestSafeDetailRedactionAndBounds(t *testing.T) {
	input := "https://user:private@example.test/?token=private password=private token=private\n" + strings.Repeat("文件", 2000)
	got := safeDetailText(input)
	if strings.Contains(got, "private") || strings.Contains(got, "\n") || len(got) > maximumErrorDetailBytes || !utf8.ValidString(got) {
		t.Fatalf("unsafe detail: %q", got)
	}
}

func TestFilesystemDiagnosticSurvivesOperationWrapping(t *testing.T) {
	err := &os.PathError{Op: "CreateFile", Path: "font/icon?tt=1.eot", Err: syscall.Errno(123)}
	first := diagnosticForError(operationError(err), "clone", Repository{}, "", time.Minute, 0)
	wrapped := &OperationError{Kind: ErrorInternal, Cause: err, Diagnostic: &first}
	second := diagnosticForError(wrapped, "clone", Repository{}, "", time.Minute, 0)
	if !strings.Contains(second.Message, `font/icon?tt=1.eot`) || second.Message != first.Message || second.Phase != first.Phase || second.Retryable {
		t.Fatalf("lost diagnostic: %+v", second)
	}
	missing := diagnosticForError(&os.PathError{Op: "open", Path: "checkout", Err: os.ErrNotExist}, "clone", Repository{}, "", time.Minute, 0)
	if missing.Code != filesystemFailureCode {
		t.Fatalf("local missing file reported as remote missing repository: %+v", missing)
	}
}
