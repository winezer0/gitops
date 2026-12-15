package gitops

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCredentialAPIEndpointsForCommonProviders(t *testing.T) {
	for _, test := range []struct {
		name       string
		host       string
		hostName   string
		credential Credential
		endpoint   string
		header     string
		value      string
	}{
		{name: "GitHub.com", host: "github.com", hostName: "github.com", credential: Credential{Provider: ProviderGitHub, Token: "token"}, endpoint: "https://api.github.com/user", header: "Authorization", value: "Bearer token"},
		{name: "GitHub Enterprise", host: "git.enterprise.test:8443", hostName: "git.enterprise.test", credential: Credential{Provider: ProviderGitHub, Token: "token"}, endpoint: "https://git.enterprise.test:8443/api/v3/user", header: "Authorization", value: "Bearer token"},
		{name: "GitLab", host: "gitlab.example.test", hostName: "gitlab.example.test", credential: Credential{Provider: ProviderGitLab, Token: "token"}, endpoint: "https://gitlab.example.test/api/v4/user", header: "PRIVATE-TOKEN", value: "token"},
		{name: "Gitea", host: "gitea.example.test", hostName: "gitea.example.test", credential: Credential{Provider: ProviderGitea, Token: "token"}, endpoint: "https://gitea.example.test/api/v1/user", header: "Authorization", value: "token token"},
		{name: "Custom", host: "git.example.test", hostName: "git.example.test", credential: Credential{Provider: ProviderCustom, Token: "token", APIURL: "https://api.example.test/user"}, endpoint: "https://api.example.test/user", header: "Authorization", value: "Bearer token"},
		{name: "Custom HTTP", host: "git.example.test", hostName: "git.example.test", credential: Credential{Provider: ProviderCustom, Token: "token", APIURL: "http://api.example.test/user"}, endpoint: "http://api.example.test/user", header: "Authorization", value: "Bearer token"},
	} {
		t.Run(test.name, func(t *testing.T) {
			endpoint, header, value, err := credentialAPIEndpoint(test.host, test.hostName, test.credential)
			if err != nil {
				t.Fatal(err)
			}
			if endpoint != test.endpoint || header != test.header || value != test.value {
				t.Fatalf("credential API route = (%q, %q, %q), want (%q, %q, %q)", endpoint, header, value, test.endpoint, test.header, test.value)
			}
		})
	}
}

func TestGitLabCredentialUsesConfiguredHTTPAPI(t *testing.T) {
	disableHTTPProxyEnvironment(t)
	var requested atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requested.Store(request.URL.Path == "/api/v4/user" && request.Header.Get("PRIVATE-TOKEN") == "token")
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	client, err := NewClient(Config{AllowedHosts: []string{host}})
	if err != nil {
		t.Fatal(err)
	}
	credential := Credential{Provider: ProviderGitLab, Token: "token", HTTPTransport: TransportHTTP}
	result, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host, Credential: &credential})
	if err != nil || !requested.Load() || result.Diagnostic.Transport != TransportHTTP || result.APIURL != server.URL+"/api/v4/user" {
		t.Fatalf("HTTP GitLab result = %#v, requested=%t, err=%v", result, requested.Load(), err)
	}
}

func TestHostCredentialUsesExplicitHTTPAPI(t *testing.T) {
	const token = "http-api-test-token"
	var received atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		received.Store(request.Header.Get("Authorization") == "Bearer "+token)
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	client, err := NewClient(Config{AllowedHosts: []string{host}})
	if err != nil {
		t.Fatal(err)
	}
	credential := Credential{Provider: ProviderCustom, Token: token, APIURL: server.URL + "/user"}
	result, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host, Credential: &credential})
	if err != nil || result.CredentialStatus != CredentialStatusAccepted || !received.Load() {
		t.Fatalf("HTTP API credential result = %#v, received = %t, error = %v", result, received.Load(), err)
	}
}

func TestTestHostCredentialAuthenticatesWithoutLeakingSecrets(t *testing.T) {
	const token = "private-gitops-credential-secret"
	var receivedHeader atomic.Value
	server := localCredentialAPIServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		receivedHeader.Store(request.Header.Get("Authorization"))
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "https://")
	var events []OperationEvent
	client, err := NewClient(Config{AllowedHosts: []string{strings.ToUpper(host)}})
	if err != nil {
		t.Fatal(err)
	}
	credential := Credential{Provider: ProviderCustom, Token: token, APIURL: server.URL + "/user"}
	result, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host, Credential: &credential, Timeout: 5 * time.Second, OnEvent: func(event OperationEvent) { events = append(events, event) }})
	if err != nil {
		t.Fatal(err)
	}
	if result.CredentialStatus != CredentialStatusAccepted || result.ProfileAccess != ProfileAccessAllowed || result.Diagnostic.Code != "git_credential_authenticated" {
		t.Fatalf("host credential result = %#v", result)
	}
	if want := "The configured provider user API accepted the saved token and allowed access to the user profile; this does not verify repository access."; result.Diagnostic.Message != want {
		t.Fatalf("credential test message = %q, want %q", result.Diagnostic.Message, want)
	}
	if got := receivedHeader.Load(); got != "Bearer "+token {
		t.Fatalf("provider API authorization = %v", got)
	}
	if strings.Contains(fmt.Sprint(result, events), token) {
		t.Fatal("credential result or operation events exposed the token")
	}
	if len(events) < 2 || events[len(events)-1].Kind != EventDiagnostic {
		t.Fatalf("credential operation events = %#v", events)
	}
}

func TestCredentialTestSucceededUsesStatusFields(t *testing.T) {
	tests := []struct {
		name          string
		credential    CredentialStatus
		profileAccess ProfileAccessStatus
		want          bool
	}{
		{name: "profile allowed", credential: CredentialStatusAccepted, profileAccess: ProfileAccessAllowed, want: true},
		{name: "SSH accepted", credential: CredentialStatusAccepted, profileAccess: ProfileAccessNotChecked, want: true},
		{name: "profile scope insufficient", credential: CredentialStatusAccepted, profileAccess: ProfileAccessInsufficientScope},
		{name: "profile denied", credential: CredentialStatusAccepted, profileAccess: ProfileAccessDenied},
		{name: "credential rejected", credential: CredentialStatusRejected, profileAccess: ProfileAccessNotChecked},
		{name: "unknown credential", credential: CredentialStatusUnknown, profileAccess: ProfileAccessNotChecked},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := credentialTestSucceeded(test.credential, test.profileAccess); got != test.want {
				t.Fatalf("credentialTestSucceeded(%q, %q) = %t, want %t", test.credential, test.profileAccess, got, test.want)
			}
		})
	}
}

func TestTestHostCredentialClassifiesScopeAndRedirectFailures(t *testing.T) {
	certificate, certificatePEM := newLocalGitCertificate(t)
	configureGitOpsHTTPSTransport(t, certificatePEM)
	var redirected atomic.Int32
	target := newLocalGitTLSServer(t, certificate, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Add(1)
	}))
	defer target.Close()
	server := newLocalGitTLSServer(t, certificate, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/scope":
			writer.WriteHeader(http.StatusForbidden)
			_, _ = writer.Write([]byte(`{"error":"insufficient_scope"}`))
		case "/redirect":
			http.Redirect(writer, request, target.URL+"/user", http.StatusFound)
		default:
			writer.WriteHeader(http.StatusUnauthorized)
			_, _ = writer.Write([]byte(`{"error":"private service response detail"}`))
		}
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "https://")
	client, err := NewClient(Config{AllowedHosts: []string{host}})
	if err != nil {
		t.Fatal(err)
	}
	scopeCredential := Credential{Provider: ProviderCustom, Token: "api-secret", APIURL: server.URL + "/scope"}
	scope, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host, Credential: &scopeCredential})
	assertCredentialTestFailure(t, err, "git_credential_api_scope_insufficient")
	if scope.CredentialStatus != CredentialStatusAccepted || scope.ProfileAccess != ProfileAccessInsufficientScope || scope.Diagnostic.Code != "git_credential_api_scope_insufficient" {
		t.Fatalf("insufficient-scope result = %#v", scope)
	}
	if scope.Diagnostic.HTTPStatusCode != http.StatusForbidden {
		t.Fatalf("insufficient-scope HTTP status = %d, want %d", scope.Diagnostic.HTTPStatusCode, http.StatusForbidden)
	}
	redirectCredential := Credential{Provider: ProviderCustom, Token: "api-secret", APIURL: server.URL + "/redirect"}
	redirect, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host, Credential: &redirectCredential})
	assertCredentialTestFailure(t, err, "git_credential_api_redirect")
	if redirect.CredentialStatus != CredentialStatusUnknown || redirect.ProfileAccess != ProfileAccessNotChecked || redirected.Load() != 0 {
		t.Fatalf("redirect result = %#v, target requests = %d", redirect, redirected.Load())
	}
	if redirect.Diagnostic.HTTPStatusCode != http.StatusFound {
		t.Fatalf("redirect HTTP status = %d, want %d", redirect.Diagnostic.HTTPStatusCode, http.StatusFound)
	}
	deniedCredential := Credential{Provider: ProviderCustom, Token: "api-secret", APIURL: server.URL + "/denied"}
	denied, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host, Credential: &deniedCredential})
	assertCredentialTestFailure(t, err, "git_credential_api_denied")
	if denied.CredentialStatus != CredentialStatusUnknown || denied.ProfileAccess != ProfileAccessDenied {
		t.Fatalf("unauthorized user API result = %#v", denied)
	}
	if denied.Diagnostic.HTTPStatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized user API HTTP status = %d, want %d", denied.Diagnostic.HTTPStatusCode, http.StatusUnauthorized)
	}
	if strings.Contains(denied.Diagnostic.Message, "private service response detail") || strings.Contains(err.Error(), "private service response detail") {
		t.Fatal("credential diagnostics exposed the API response body")
	}
}

func TestTestHostCredentialRejectsMissingOrUnapprovedCredentialAPIHost(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "https://")
	client, err := NewClient(Config{AllowedHosts: []string{host}})
	if err != nil {
		t.Fatal(err)
	}
	missing, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host})
	assertCredentialTestFailure(t, err, "git_host_credential_not_configured")
	if missing.CredentialStatus != CredentialStatusUnknown || missing.ProfileAccess != ProfileAccessNotChecked {
		t.Fatalf("missing credential result = %#v, %v", missing, err)
	}
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer target.Close()
	unapprovedCredential := Credential{Provider: ProviderCustom, Token: "secret", APIURL: target.URL + "/user"}
	unapproved, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host, Credential: &unapprovedCredential})
	assertCredentialTestFailure(t, err, "git_credential_api_host_not_allowed")
	if unapproved.CredentialStatus != CredentialStatusUnknown || unapproved.ProfileAccess != ProfileAccessNotChecked {
		t.Fatalf("unapproved API host result = %#v, %v", unapproved, err)
	}
}

func TestTestHostCredentialTimeoutIsClassified(t *testing.T) {
	certificate, certificatePEM := newLocalGitCertificate(t)
	configureGitOpsHTTPSTransport(t, certificatePEM)
	server := newLocalGitTLSServer(t, certificate, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "https://")
	client, err := NewClient(Config{AllowedHosts: []string{host}})
	if err != nil {
		t.Fatal(err)
	}
	credential := Credential{Provider: ProviderCustom, Token: "secret", APIURL: server.URL + "/user"}
	result, err := client.TestHostCredential(context.Background(), CredentialTestRequest{Host: host, Credential: &credential, Timeout: 20 * time.Millisecond})
	assertCredentialTestFailure(t, err, "git_credential_api_timeout")
	if result.CredentialStatus != CredentialStatusUnknown || result.ProfileAccess != ProfileAccessNotChecked || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout result = %#v, %v", result, err)
	}
}

func TestSSHCredentialFailureSeparatesRejectionFromHostTrust(t *testing.T) {
	finish := func(status CredentialStatus, profileAccess ProfileAccessStatus, code, phase, message, recommendation string, retryable bool, cause error) (CredentialTestResult, error) {
		result := CredentialTestResult{
			CredentialStatus: status,
			ProfileAccess:    profileAccess,
			Diagnostic:       Diagnostic{Code: code, Phase: phase, Message: message, Recommendation: recommendation, Retryable: retryable},
		}
		return result, &CredentialTestError{Diagnostic: result.Diagnostic, cause: cause}
	}

	rejected, err := finishSSHCredentialFailure(context.Background(), errors.New("ssh: unable to authenticate"), finish)
	assertCredentialTestFailure(t, err, "credential_rejected")
	if rejected.CredentialStatus != CredentialStatusRejected || rejected.ProfileAccess != ProfileAccessNotChecked {
		t.Fatalf("rejected SSH credential status = %#v", rejected)
	}

	untrustedHost, err := finishSSHCredentialFailure(context.Background(), ErrSSHHostKeyNotTrusted, finish)
	assertCredentialTestFailure(t, err, "git_ssh_host_key_unknown")
	if untrustedHost.CredentialStatus != CredentialStatusUnknown || untrustedHost.ProfileAccess != ProfileAccessNotChecked {
		t.Fatalf("untrusted SSH host status = %#v", untrustedHost)
	}
}

func assertCredentialTestFailure(t *testing.T, err error, code string) *CredentialTestError {
	t.Helper()
	var credentialTestError *CredentialTestError
	if !errors.As(err, &credentialTestError) {
		t.Fatalf("credential test error = %T %v, want *CredentialTestError", err, err)
	}
	if credentialTestError.Diagnostic.Code != code || ErrorCode(err) != code {
		t.Fatalf("credential test error code = %q / %q, want %q", credentialTestError.Diagnostic.Code, ErrorCode(err), code)
	}
	return credentialTestError
}

func localCredentialAPIServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	certificate, certificatePEM := newLocalGitCertificate(t)
	configureGitOpsHTTPSTransport(t, certificatePEM)
	return newLocalGitTLSServer(t, certificate, handler)
}

func configureGitOpsHTTPSTransport(t *testing.T, certificatePEM []byte) {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certificatePEM) {
		t.Fatal("failed to trust local GitOps test certificate")
	}
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = previous
		transport.CloseIdleConnections()
	})
}
