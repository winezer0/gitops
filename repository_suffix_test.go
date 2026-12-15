package gitops

import (
	"context"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProbeAndCloneUseVerifiedGitSuffix(t *testing.T) {
	disableHTTPProxyEnvironment(t)
	bare := createBareFixture(t)
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		backend += ".exe"
	}
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend is unavailable")
	}
	gitHandler := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(bare), "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if strings.HasPrefix(request.URL.Path, "/remote/") {
			writer.WriteHeader(http.StatusInternalServerError)
			return
		}
		if strings.HasPrefix(request.URL.Path, "/alias/") {
			request.URL.Path = strings.Replace(request.URL.Path, "/alias/", "/remote.git/", 1)
		}
		gitHandler.ServeHTTP(writer, request)
	}))
	defer server.Close()
	client, err := NewClient(Config{})
	if err != nil {
		t.Fatal(err)
	}
	probe, err := client.Probe(context.Background(), ProbeRequest{URL: server.URL + "/remote"})
	if err != nil || probe.Repository.URL != server.URL+"/remote.git" {
		t.Fatalf("probe = %#v, %v", probe, err)
	}
	control, err := client.Probe(context.Background(), ProbeRequest{URL: server.URL + "/alias"})
	if err != nil || control.Repository.URL != server.URL+"/alias" || control.Diagnostic.Code == "git_repository_suffix_applied" {
		t.Fatalf("valid suffix-free repository changed = %#v, %v", control, err)
	}
	clone, err := client.Clone(context.Background(), CloneRequest{URL: server.URL + "/remote", Destination: filepath.Join(t.TempDir(), "checkout")})
	if err != nil || clone.Repository.URL != server.URL+"/remote.git" {
		t.Fatalf("clone = %#v, %v", clone, err)
	}
}

func TestGitSuffixCandidateOnlyAfterRemoteReferenceFailure(t *testing.T) {
	for _, test := range []struct {
		name, url string
		err       error
		want      string
	}{
		{"remote failure", "http://git.example.test/group/repo", &OperationError{Kind: ErrorInternal}, "http://git.example.test/group/repo.git"},
		{"already suffixed", "http://git.example.test/group/repo.git", &OperationError{Kind: ErrorNotFound}, ""},
		{"authentication failure", "http://git.example.test/group/repo", &OperationError{Kind: ErrorAuthentication}, ""},
		{"SSH address", "ssh://git@git.example.test/group/repo", &OperationError{Kind: ErrorInternal}, ""},
		{"successful reference", "http://git.example.test/group/repo", nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository, err := ParseURL(test.url)
			if err != nil {
				t.Fatal(err)
			}
			if got := gitSuffixCandidate(repository, test.err); got != test.want {
				t.Fatalf("candidate = %q, want %q", got, test.want)
			}
		})
	}
}

func TestProbeTriesGitSuffixAfterHTTPServerFailure(t *testing.T) {
	disableHTTPProxyEnvironment(t)
	var suffixRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if strings.Contains(request.URL.Path, "repo.git/") {
			suffixRequests.Add(1)
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		writer.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	client, err := NewClient(Config{})
	if err != nil {
		t.Fatal(err)
	}
	result, probeErr := client.Probe(context.Background(), ProbeRequest{URL: server.URL + "/group/repo"})
	if ErrorCode(probeErr) != string(ErrorAuthentication) || result.Diagnostic == nil || result.Diagnostic.HTTPStatusCode != http.StatusUnauthorized {
		t.Fatalf("suffix authentication failure = %#v, %v", result.Diagnostic, probeErr)
	}
	_, cloneErr := client.Clone(context.Background(), CloneRequest{URL: server.URL + "/group/repo", Destination: filepath.Join(t.TempDir(), "checkout")})
	if ErrorCode(cloneErr) != string(ErrorAuthentication) {
		t.Fatalf("suffix clone failure = %v, want authentication", cloneErr)
	}
	if suffixRequests.Load() == 0 {
		t.Fatal("the .git candidate was not requested after HTTP 500")
	}
}
