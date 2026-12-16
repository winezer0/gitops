package gitops

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestAuthenticationFailureWithConfiguredTokenIsNotRetried(t *testing.T) {
	const username = "fallback-test-user"
	const token = "fallback-test-secret"
	var requests atomic.Int32
	var receivedCredential atomic.Bool
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		requestUsername, requestToken, ok := request.BasicAuth()
		receivedCredential.Store(ok && requestUsername == username && requestToken == token)
		writer.Header().Set("WWW-Authenticate", `Basic realm="gitops-test"`)
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = writer.Write([]byte("private service response detail"))
	}))
	listener := &connectionCounterListener{Listener: server.Listener}
	server.Listener = listener
	server.StartTLS()
	defer server.Close()

	certificate := server.Certificate()
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw})
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	t.Setenv("no_proxy", "127.0.0.1,localhost")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("all_proxy", "")

	url := strings.TrimSuffix(server.URL, "/") + "/team/private.git"
	repository, err := ParseURL(url)
	if err != nil {
		t.Fatal("failed to parse local test repository URL")
	}
	client, err := NewClient(Config{
		AllowedHosts:                      []string{repository.Host},
		FallbackGitTransportOnAuthFailure: true,
		Timeout:                           10 * time.Second,
		CABundle:                          certificatePEM,
		CredentialForRepository: func(requested Repository) (Credential, error) {
			if requested.Host != repository.Host {
				return Credential{}, ErrHostNotAllowed
			}
			return Credential{Username: username, Token: token}, nil
		},
	})
	if err != nil {
		t.Fatal("failed to create test Git client")
	}
	probe, err := client.Probe(context.Background(), ProbeRequest{URL: url})
	if ErrorCode(err) != string(ErrorAuthentication) {
		t.Fatalf("authentication error code = %s, want %s", ErrorCode(err), ErrorAuthentication)
	}
	if probe.Diagnostic == nil || probe.Diagnostic.HTTPStatusCode != http.StatusUnauthorized {
		t.Fatalf("authentication diagnostic HTTP status = %#v, want %d", probe.Diagnostic, http.StatusUnauthorized)
	}
	if strings.Contains(probe.Diagnostic.Message, "private service response detail") || strings.Contains(err.Error(), "private service response detail") {
		t.Fatal("authentication diagnostics exposed the server response body")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatal("authentication error exposed the test token")
	}
	if !receivedCredential.Load() {
		t.Fatal("the local Git server did not receive the configured credential")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("Git server request count = %d, want 1", got)
	}
	if got := listener.connections.Load(); got != 1 {
		t.Fatalf("TLS connection count = %d, want 1; an authentication failure must not retry through go-git", got)
	}
}

func TestShouldFallbackUsesAlternateCredentialsOnlyAfterAuthenticationFailure(t *testing.T) {
	client, err := NewClient(Config{FallbackGitTransportOnAuthFailure: true, DiscoverSSHKeys: true})
	if err != nil {
		t.Fatal(err)
	}
	repository := Repository{Transport: "https"}
	authenticationFailure := &OperationError{Kind: ErrorAuthentication}
	networkFailure := &OperationError{Kind: ErrorNetwork}
	tests := []struct {
		name       string
		repository Repository
		credential Credential
		err        error
		want       bool
	}{
		{name: "anonymous authentication rejection", repository: repository, err: authenticationFailure, want: true},
		{name: "HTTP authentication rejection", repository: Repository{Transport: "http"}, err: authenticationFailure, want: true},
		{name: "HTTP network errors do not fallback", repository: Repository{Transport: "http"}, err: networkFailure},
		{name: "network errors do not fallback", repository: repository, err: networkFailure},
		{name: "configured SSH key permits fallback despite HTTPS token", repository: repository, credential: Credential{Token: "token", SSHPrivateKey: []byte("key")}, err: authenticationFailure, want: true},
		{name: "configured HTTPS failure never uses local SSH", repository: repository, credential: Credential{Token: "token"}, err: authenticationFailure, want: false},
		{name: "ssh source does not fallback", repository: Repository{Transport: "ssh"}, err: authenticationFailure},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := client.shouldFallbackSSH(test.repository, test.credential, test.err); got != test.want {
				t.Fatalf("shouldFallbackSSH() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestShouldFallbackHTTPSRequiresConfiguredHTTPSCredential(t *testing.T) {
	client, err := NewClient(Config{FallbackGitTransportOnAuthFailure: true})
	if err != nil {
		t.Fatal(err)
	}
	authenticationFailure := &OperationError{Kind: ErrorAuthentication}
	tests := []struct {
		name       string
		credential Credential
		err        error
		want       bool
	}{
		{name: "HTTPS token permits fallback", credential: Credential{Token: "token"}, err: authenticationFailure, want: true},
		{name: "HTTPS password permits fallback", credential: Credential{Password: "password"}, err: authenticationFailure, want: true},
		{name: "missing SSH credential permits HTTPS routing", credential: Credential{Token: "token"}, err: ErrCredentialNotConfigured, want: true},
		{name: "SSH-only credential does not fallback", credential: Credential{SSHPrivateKey: []byte("key")}, err: authenticationFailure},
		{name: "network error does not fallback", credential: Credential{Token: "token"}, err: &OperationError{Kind: ErrorNetwork}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := client.shouldFallbackHTTPS(Repository{Transport: "ssh"}, test.credential, test.err); got != test.want {
				t.Fatalf("shouldFallbackHTTPS() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestSSHFallbackAlwaysUsesHTTPS(t *testing.T) {
	client, err := NewClient(Config{CredentialForRepository: func(Repository) (Credential, error) {
		return Credential{Token: "token", HTTPTransport: TransportHTTP}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	repository, err := ParseURL("ssh://git@git.example.test/group/repo.git")
	if err != nil {
		t.Fatal(err)
	}
	fallback, _, err := client.prepareHTTPSFallback(context.Background(), repository)
	if err != nil || fallback.URL != "https://git.example.test/group/repo.git" {
		t.Fatalf("fallback = %#v, %v", fallback, err)
	}
}

func TestFallbackFailureDiagnosticDoesNotExposeOriginalError(t *testing.T) {
	const secret = "fallback-secret-value"
	err := fallbackFailure(fmt.Errorf("HTTPS token %s was rejected", secret), ErrSSHHostKeyTrustNotConfigured, Repository{Host: "git.example.test", Transport: "https"}, "main", time.Minute, time.Second)
	var operationError *OperationError
	if !errors.As(err, &operationError) {
		t.Fatalf("fallback error type = %T, want *OperationError", err)
	}
	if operationError.Diagnostic.Code != "git_transport_fallback_failed" || operationError.Diagnostic.Transport != sshFallbackTransport {
		t.Fatalf("fallback diagnostic = %#v", operationError.Diagnostic)
	}
	if strings.Contains(operationError.Diagnostic.Message, secret) || strings.Contains(operationError.Diagnostic.Recommendation, secret) {
		t.Fatal("fallback diagnostic exposed credential data")
	}
}

func TestFallbackSuccessDiagnosticExplainsRepositoryAccessBoundary(t *testing.T) {
	tests := []struct {
		name      string
		transport string
		want      string
	}{
		{
			name:      "HTTP",
			transport: TransportHTTP,
			want:      "HTTP repository authentication was rejected; repository access succeeded over SSH.",
		},
		{
			name:      "HTTPS",
			transport: TransportHTTPS,
			want:      "HTTPS repository authentication was rejected; repository access succeeded over SSH.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			diagnostic := fallbackSuccessDiagnostic(
				Repository{Host: "git.example.test", Transport: test.transport},
				"main", time.Minute, time.Second, "local SSH config and key discovery",
			)
			if diagnostic.Code != "git_transport_fallback_succeeded" || diagnostic.Message != test.want {
				t.Fatalf("fallback diagnostic = %#v", diagnostic)
			}
			wantRecommendation := "SSH credential source: local SSH config and key discovery. To use " + test.name + ", verify that the token and account can read this repository. The user API credential test does not verify repository access."
			if diagnostic.Recommendation != wantRecommendation {
				t.Fatalf("fallback recommendation = %q, want %q", diagnostic.Recommendation, wantRecommendation)
			}
		})
	}
}

func TestHTTPSAuthenticationFailureFallsBackToSSHForProbeAndClone(t *testing.T) {
	bare := createBareFixture(t)
	sshListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sshListener.Close()

	_, hostPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPrivate)
	if err != nil {
		t.Fatal(err)
	}
	_, userPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	userSigner, err := ssh.NewSignerFromKey(userPrivate)
	if err != nil {
		t.Fatal(err)
	}
	userBlock, err := ssh.MarshalPrivateKey(userPrivate, "fallback-test")
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), userSigner.PublicKey().Marshal()) {
			return nil, fmt.Errorf("unexpected SSH identity")
		}
		return nil, nil
	}}
	serverConfig.AddHostKey(hostSigner)
	go serveGitUploadPackOverSSH(sshListener, serverConfig, bare, "/team/private.git")

	_, sshDir := prepareSSHHome(t)
	identityPath := filepath.Join(sshDir, "fallback-key")
	if err := os.WriteFile(identityPath, pem.EncodeToMemory(userBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	sshConfig := fmt.Sprintf("Host 127.0.0.1\n  Port %s\n  IdentityFile %s\n", strings.Split(sshListener.Addr().String(), ":")[1], identityPath)
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte(sshConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	var httpsRequests atomic.Int32
	httpsServer := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		httpsRequests.Add(1)
		writer.Header().Set("WWW-Authenticate", `Basic realm="fallback-test"`)
		writer.WriteHeader(http.StatusUnauthorized)
	}))
	defer httpsServer.Close()
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	t.Setenv("no_proxy", "127.0.0.1,localhost")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("all_proxy", "")

	certificate := httpsServer.Certificate()
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw})
	client, err := NewClient(Config{
		AllowedHosts:                      []string{"127.0.0.1"},
		CABundle:                          certificatePEM,
		DiscoverSSHKeys:                   true,
		FallbackGitTransportOnAuthFailure: true,
		SSHConfigDir:                      sshDir,
		SSHHostKeyCallback:                ssh.FixedHostKey(hostSigner.PublicKey()),
		Timeout:                           10 * time.Second,
		CredentialForRepository: func(repository Repository) (Credential, error) {
			if repository.Transport == "ssh" {
				return Credential{Token: "https-token-must-not-cross-transport"}, nil
			}
			return Credential{}, ErrCredentialNotConfigured
		},
	})
	if err != nil {
		t.Fatal("failed to create Git client")
	}
	repositoryURL := strings.TrimSuffix(httpsServer.URL, "/") + "/team/private"
	probe, err := client.Probe(context.Background(), ProbeRequest{URL: repositoryURL, Ref: "main"})
	if err != nil {
		var operationError *OperationError
		if errors.As(err, &operationError) {
			t.Fatalf("SSH fallback probe failed: %v (%#v)", err, operationError.Diagnostic)
		}
		t.Fatalf("SSH fallback probe failed: %v", err)
	}
	if probe.Repository.Transport != TransportSSH || probe.Diagnostic == nil || probe.Diagnostic.Transport != sshFallbackTransport {
		t.Fatalf("probe did not return the successful URL and fallback diagnostic: %#v", probe)
	}
	if probe.Diagnostic.HTTPStatusCode != http.StatusUnauthorized {
		t.Fatalf("fallback diagnostic HTTP status = %d, want %d", probe.Diagnostic.HTTPStatusCode, http.StatusUnauthorized)
	}
	if !strings.Contains(probe.Diagnostic.Recommendation, "local SSH config and key discovery") {
		t.Fatalf("fallback diagnostic did not identify the SSH credential source: %#v", probe.Diagnostic)
	}
	if probe.ResolvedCommit == "" {
		t.Fatal("fallback probe did not resolve the expected branch")
	}
	if !strings.HasSuffix(probe.Repository.URL, "/team/private.git") {
		t.Fatalf("SSH fallback omitted suffix retry: %s", probe.Repository.URL)
	}

	destination := filepath.Join(t.TempDir(), "checkout")
	clone, err := client.Clone(context.Background(), CloneRequest{URL: repositoryURL, Ref: "main", Destination: destination})
	if err != nil {
		t.Fatalf("SSH fallback clone failed: %v", err)
	}
	if clone.Repository.Transport != TransportSSH {
		t.Fatalf("clone result transport = %q, want actual SSH transport", clone.Repository.Transport)
	}
	if valid, _, err := client.ValidateCheckout(destination, probe.Repository.URL, clone.Commit); err != nil || !valid {
		t.Fatalf("fallback checkout origin was not restored: valid=%t err=%v", valid, err)
	}
	if got := httpsRequests.Load(); got != 2 {
		t.Fatalf("HTTPS auth attempts = %d, want one per operation", got)
	}
}

func TestSSHFallbackURLDropsHTTPSPortAndPreservesPath(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			repository, err := ParseURL(scheme + "://git.example.test:8443/group/repo.git")
			if err != nil {
				t.Fatal(err)
			}
			got, err := sshFallbackURL(repository)
			if err != nil {
				t.Fatal(err)
			}
			if want := "ssh://git@git.example.test/group/repo.git"; got != want {
				t.Fatalf("SSH fallback URL = %q, want %q", got, want)
			}
		})
	}
}

func TestHTTPSFallbackURLUsesRepositoryHostAndPath(t *testing.T) {
	repository, err := ParseURL("ssh://git@git.example.test:2222/group/repo.git")
	if err != nil {
		t.Fatal(err)
	}
	got, err := httpsFallbackURL(repository)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://git.example.test/group/repo.git"; got != want {
		t.Fatalf("HTTPS fallback URL = %q, want %q", got, want)
	}
}

func TestHTTPSFallbackUsesExplicitRequestCredential(t *testing.T) {
	repository, err := ParseURL("ssh://git@git.example.test/group/repo.git")
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{CredentialForRepository: func(Repository) (Credential, error) {
		return Credential{Token: "configured-token"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	explicit := Credential{Username: "request-user", Token: "request-token"}
	_, got, err := client.prepareHTTPSFallback(context.Background(), repository, &explicit)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != explicit.Username || got.Token != explicit.Token {
		t.Fatalf("HTTPS fallback credential = %#v, want %#v", got, explicit)
	}
}

func TestSSHFallbackUsesExplicitRequestCredential(t *testing.T) {
	repository, err := ParseURL("https://git.example.test/group/repo.git")
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{CredentialForRepository: func(Repository) (Credential, error) {
		return Credential{}, ErrCredentialNotConfigured
	}})
	if err != nil {
		t.Fatal(err)
	}
	explicit := Credential{Username: "git", SSHPrivateKey: []byte("request-key")}
	_, got, err := client.prepareSSHFallback(context.Background(), repository, explicit, &explicit)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.SSHPrivateKey) != string(explicit.SSHPrivateKey) || got.Username != explicit.Username {
		t.Fatalf("SSH fallback credential = %#v, want %#v", got, explicit)
	}
}

type connectionCounterListener struct {
	net.Listener
	connections atomic.Int32
}

func (listener *connectionCounterListener) Accept() (net.Conn, error) {
	connection, err := listener.Listener.Accept()
	if err == nil {
		listener.connections.Add(1)
	}
	return connection, err
}
