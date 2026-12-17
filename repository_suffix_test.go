package gitops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gitTransport "github.com/go-git/go-git/v5/plumbing/transport"
	"golang.org/x/crypto/ssh"
)

func TestProbeAndCloneUseVerifiedGitSuffix(t *testing.T) {
	disableHTTPProxyEnvironment(t)
	gitHandler := localGitHTTPBackend(t)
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

func localGitHTTPBackend(t *testing.T) http.Handler {
	t.Helper()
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
	return &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(bare), "GIT_HTTP_EXPORT_ALL=1"}}
}

func TestClientCloneChecksFinalWorkspaceSize(t *testing.T) {
	disableHTTPProxyEnvironment(t)
	server := httptest.NewServer(localGitHTTPBackend(t))
	defer server.Close()
	const maximum = 1 << 20
	for _, test := range []struct {
		name     string
		mutation string
		want     error
	}{
		{name: "valid checkout"},
		{name: "oversized at publication", mutation: "oversized", want: ErrCloneSizeLimit},
		{name: "root removed at publication", mutation: "removed", want: os.ErrNotExist},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, err := NewClient(Config{MaxCloneBytes: maximum})
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			destination := filepath.Join(root, "checkout")
			validated := false
			result, err := client.Clone(context.Background(), CloneRequest{
				URL: server.URL + "/remote.git", Destination: destination,
				OnEvent: func(event OperationEvent) {
					if event.Phase != clonePhaseValidation {
						return
					}
					validated = true
					staging, err := filepath.Glob(filepath.Join(root, ".checkout.gitops-stage-*"))
					if err != nil || len(staging) != 1 {
						t.Fatalf("staging directories = %v, %v", staging, err)
					}
					switch test.mutation {
					case "oversized":
						if err := os.WriteFile(filepath.Join(staging[0], "oversized"), make([]byte, maximum+1), 0600); err != nil {
							t.Fatal(err)
						}
					case "removed":
						if err := os.Rename(staging[0], filepath.Join(root, "removed-workspace")); err != nil {
							t.Fatal(err)
						}
					}
				},
			})
			if !validated || !errors.Is(err, test.want) {
				t.Fatalf("clone validation reached=%t, error=%v; want %v", validated, err, test.want)
			}
			if test.want != nil {
				assertPathDoesNotExist(t, destination)
				return
			}
			size, err := directorySize(destination)
			if err != nil || size <= 0 || result.SizeBytes != size {
				t.Fatalf("published size = %d, measured size=%d, error=%v", result.SizeBytes, size, err)
			}
		})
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
		{"SSH URL missing repository", "ssh://user@git.example.test:2222/group/repo", gitTransport.ErrRepositoryNotFound, "ssh://user@git.example.test:2222/group/repo.git"},
		{"SSH SCP missing repository", "user@git.example.test:group/repo", gitTransport.ErrRepositoryNotFound, "user@git.example.test:group/repo.git"},
		{"SSH already suffixed", "git@git.example.test:group/repo.git", gitTransport.ErrRepositoryNotFound, ""},
		{"SSH host key", "git@git.example.test:group/repo", ErrSSHHostKeyChanged, ""},
		{"SSH unknown host key", "git@git.example.test:group/repo", ErrSSHHostKeyNotTrusted, ""},
		{"SSH authentication", "git@git.example.test:group/repo", gitTransport.ErrAuthenticationRequired, ""},
		{"SSH missing local file", "git@git.example.test:group/repo", &os.PathError{Op: "open", Path: "key", Err: os.ErrNotExist}, ""},
		{"SSH deadline", "git@git.example.test:group/repo", context.DeadlineExceeded, ""},
		{"SSH unstructured not found", "git@git.example.test:group/repo", errors.New("object not found"), ""},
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

func TestSSHProbeAndCloneUseVerifiedGitSuffix(t *testing.T) {
	bare := createBareFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "test")
	if err != nil {
		t.Fatal(err)
	}
	credential := Credential{Username: "git", SSHPrivateKey: pem.EncodeToMemory(block)}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, public ssh.PublicKey) (*ssh.Permissions, error) {
		if string(public.Marshal()) != string(signer.PublicKey().Marshal()) {
			return nil, errors.New("unexpected key")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	go serveGitUploadPackOverSSH(listener, config, bare, "/repo.git")
	client, err := NewClient(Config{AllowedHosts: []string{listener.Addr().String()}, SSHHostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("ssh://git@%s/repo", listener.Addr())
	probe, err := client.Probe(context.Background(), ProbeRequest{URL: url, Ref: "main", Credential: &credential})
	if err != nil || probe.Repository.URL != url+".git" || probe.Diagnostic.Code != "git_repository_suffix_applied" {
		t.Fatalf("probe=%+v err=%v", probe, err)
	}
	clone, err := client.Clone(context.Background(), CloneRequest{URL: url, Ref: "main", Credential: &credential, Destination: filepath.Join(t.TempDir(), "checkout")})
	if err != nil || clone.Repository.URL != url+".git" || clone.Commit != probe.ResolvedCommit {
		t.Fatalf("clone=%+v err=%v", clone, err)
	}
	if _, err := os.Stat(filepath.Join(clone.Path, "README.md")); err != nil {
		t.Fatal(err)
	}
	if valid, _, err := client.ValidateCheckout(clone.Path, url+".git", clone.Commit); err != nil || !valid {
		t.Fatalf("origin or checkout invalid: %t %v", valid, err)
	}
	for _, mode := range []string{"host", "explicit", "resolver"} {
		t.Run("configured_before_local_"+mode, func(t *testing.T) {
			blocked := filepath.Join(t.TempDir(), "not-a-directory")
			if err := os.WriteFile(blocked, []byte("not an SSH configuration directory"), 0600); err != nil {
				t.Fatal(err)
			}
			configuration := Config{AllowedHosts: []string{listener.Addr().String()}, SSHHostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), DiscoverSSHKeys: true, SSHConfigDir: blocked, Timeout: 10 * time.Second}
			var explicit *Credential
			switch mode {
			case "host":
				configuration.CredentialsByHost = map[string]ProtocolCredentials{listener.Addr().String(): {TransportSSH: credential}}
			case "explicit":
				configuration.DefaultCredentials = ProtocolCredentials{TransportSSH: {SSHPrivateKey: []byte("invalid key")}}
				explicit = &credential
			case "resolver":
				configuration.CredentialForRepository = func(Repository) (Credential, error) { return credential, nil }
			}
			configured, err := NewClient(configuration)
			if err != nil {
				t.Fatal(err)
			}
			checked, err := configured.Probe(context.Background(), ProbeRequest{URL: url, Ref: "main", Credential: explicit})
			if err != nil || checked.ResolvedCommit != probe.ResolvedCommit {
				t.Fatalf("configured identity lost to local config: %+v %v", checked, err)
			}
			cloned, err := configured.Clone(context.Background(), CloneRequest{URL: url, Ref: "main", Credential: explicit, Destination: filepath.Join(t.TempDir(), "checkout")})
			if err != nil || cloned.Commit != probe.ResolvedCommit {
				t.Fatalf("configured clone lost to local config: %+v %v", cloned, err)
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
