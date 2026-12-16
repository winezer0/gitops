package gitops

import (
	"context"
	"errors"
	"io/fs"
	"reflect"
	"testing"
	"time"

	gittransport "github.com/go-git/go-git/v5/plumbing/transport"
)

func TestCredentialScopeValidation(t *testing.T) {
	for _, test := range []struct {
		name   string
		config Config
		want   error
	}{
		{"empty", Config{}, nil},
		{"password", Config{DefaultCredentials: ProtocolCredentials{TransportHTTPS: {Password: "password"}}}, nil},
		{"key file", Config{DefaultCredentials: ProtocolCredentials{TransportSSH: {SSHPrivateKeyPath: "not-read-at-setup"}}}, nil},
		{"invalid protocol", Config{DefaultCredentials: ProtocolCredentials{"ftp": {Token: "secret"}}}, ErrUnsupportedTransport},
		{"wrong key protocol", Config{DefaultCredentials: ProtocolCredentials{TransportSSH: {Token: "secret"}}}, ErrCredentialNotConfigured},
		{"conflicting key", Config{DefaultCredentials: ProtocolCredentials{TransportSSH: {SSHPrivateKey: []byte("secret"), SSHPrivateKeyPath: "key"}}}, ErrInvalidLocalRequest},
		{"invalid host", Config{CredentialsByHost: map[string]ProtocolCredentials{"https://host": {}}}, ErrInvalidURL},
		{"duplicate host", Config{CredentialsByHost: map[string]ProtocolCredentials{"HOST": {}, "host": {}}}, ErrInvalidURL},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewClient(test.config)
			if !errors.Is(err, test.want) {
				t.Fatalf("got %v want %v", err, test.want)
			}
		})
	}
}

func TestCredentialPlanRetainsDistinctProtocols(t *testing.T) {
	client, err := NewClient(Config{CredentialsByHost: map[string]ProtocolCredentials{"git.example.test": {TransportHTTPS: {Token: "same-token"}, TransportHTTP: {Token: "same-token"}}}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := client.PlanCredentials("git.example.test/group/repo")
	if err != nil || len(plan) != 2 || plan[0].Transport != TransportHTTPS || plan[1].Transport != TransportHTTP {
		t.Fatalf("protocol identities were incorrectly deduplicated: %+v %v", plan, err)
	}
}

func TestAuthPlanConfiguredPriority(t *testing.T) {
	for _, test := range []struct {
		name, input    string
		host, defaults ProtocolCredentials
		want           []string
		wantError      bool
	}{
		{"SSH input uses PAT", "git@git.example.test:ai/so-group/client.git", ProtocolCredentials{TransportHTTPS: {Token: "host-pat"}}, nil, []string{"https://git.example.test/ai/so-group/client.git"}, false},
		{"URL protocol breaks host tie", "git@git.example.test:team/repo.git", ProtocolCredentials{TransportHTTPS: {Token: "host-pat"}, TransportSSH: {SSHPrivateKey: []byte("host-key")}}, ProtocolCredentials{TransportHTTPS: {Token: "default-pat"}}, []string{"git@git.example.test:team/repo.git", "https://git.example.test/team/repo.git", "https://git.example.test/team/repo.git"}, false},
		{"host beats matching default", "https://git.example.test/team/repo.git", ProtocolCredentials{TransportSSH: {SSHPrivateKey: []byte("host-key")}}, ProtocolCredentials{TransportHTTPS: {Token: "default-pat"}}, []string{"ssh://git@git.example.test/team/repo.git", "https://git.example.test/team/repo.git"}, false},
		{"no config retains discovery", "git@git.example.test:team/repo.git", nil, nil, []string{"git@git.example.test:team/repo.git"}, false},
		{"custom SSH port not guessed", "ssh://git@git.example.test:2222/team/repo.git", ProtocolCredentials{TransportHTTPS: {Token: "host-pat"}}, nil, nil, true},
		{"standard SSH port converts", "ssh://git@git.example.test:22/team/repo.git", ProtocolCredentials{TransportHTTPS: {Token: "host-pat"}}, nil, []string{"https://git.example.test/team/repo.git"}, false},
		{"no plaintext downgrade", "git@git.example.test:team/repo.git", ProtocolCredentials{TransportHTTP: {Token: "http-pat"}}, nil, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			auth := Config{CredentialsByHost: map[string]ProtocolCredentials{"git.example.test": test.host}, DefaultCredentials: test.defaults}
			plan, err := (&Client{config: auth}).PlanCredentials(test.input)
			if (err != nil) != test.wantError {
				t.Fatalf("plan error = %v", err)
			}
			var urls []string
			for _, candidate := range plan {
				urls = append(urls, candidate.URL)
			}
			if !reflect.DeepEqual(urls, test.want) {
				t.Fatalf("URLs = %v, want %v", urls, test.want)
			}
			if !test.wantError && test.host != nil && plan[0].Credential == nil {
				t.Fatal("configured credential lost to local discovery")
			}
		})
	}
}

func TestCredentialFallbackBoundaries(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"repository access", &OperationError{Kind: ErrorNotFound, Cause: gittransport.ErrRepositoryNotFound}, true},
		{"authentication", &OperationError{Kind: ErrorAuthentication}, true},
		{"missing credential", &OperationError{Kind: ErrorCredentialMissing}, true},
		{"changed fingerprint", &OperationError{Kind: ErrorAuthentication, Cause: ErrSSHHostKeyChanged}, false},
		{"unknown fingerprint", &OperationError{Kind: ErrorAuthentication, Cause: ErrSSHHostKeyNotTrusted}, false},
		{"missing local file", &OperationError{Kind: ErrorNotFound, Cause: fs.ErrNotExist}, false},
		{"missing ref", &OperationError{Kind: ErrorInvalidRef, Cause: ErrInvalidReference}, false},
		{"network", &OperationError{Kind: ErrorNetwork}, false},
		{"host denied", ErrHostNotAllowed, false},
		{"canceled", context.Canceled, false},
		{"timeout", context.DeadlineExceeded, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := canTryNextCredential(test.err); got != test.want {
				t.Fatalf("fallback=%t want=%t", got, test.want)
			}
		})
	}
}

func TestCredentialPlanRecoversRepositoryNotFound(t *testing.T) {
	auth := Config{CredentialsByHost: map[string]ProtocolCredentials{"git.example.test": {TransportSSH: {SSHPrivateKey: []byte("ssh-key")}, TransportHTTPS: {Token: "pat"}}}}
	var urls []string
	result, attempts, err := executeCredentialPlan(context.Background(), credentialExecution{Client: &Client{config: auth}, URL: "git@git.example.test:team/repo.git", Timeout: time.Second}, func(ctx context.Context, _ *Client, candidate CredentialAttempt) (string, error) {
		urls = append(urls, candidate.URL)
		if candidate.Transport == TransportSSH {
			return "", &OperationError{Kind: ErrorNotFound, Cause: gittransport.ErrRepositoryNotFound}
		}
		if candidate.Credential.Token != "pat" {
			t.Fatal("PAT not selected")
		}
		return "resolved commit", nil
	})
	if err != nil || result != "resolved commit" || len(urls) != 2 || len(attempts) != 2 || attempts[0].Succeeded || !attempts[1].Succeeded {
		t.Fatalf("result=%q attempts=%v error=%v", result, attempts, err)
	}
}

func TestCredentialPlanSharesDeadline(t *testing.T) {
	auth := Config{CredentialsByHost: map[string]ProtocolCredentials{"git.example.test": {TransportHTTPS: {Token: "first"}}}, DefaultCredentials: ProtocolCredentials{TransportHTTPS: {Token: "second"}}}
	ctx, cancel := context.WithCancel(context.Background())
	count := 0
	_, _, err := executeCredentialPlan(ctx, credentialExecution{Client: &Client{config: auth}, URL: "https://git.example.test/team/repo.git", Timeout: time.Second}, func(attemptCtx context.Context, _ *Client, _ CredentialAttempt) (string, error) {
		count++
		if _, ok := attemptCtx.Deadline(); !ok {
			t.Fatal("no shared deadline")
		}
		cancel()
		return "", context.Canceled
	})
	if !errors.Is(err, context.Canceled) || count != 1 {
		t.Fatalf("attempts=%d error=%v", count, err)
	}
}

func TestSubmoduleConfiguredCredentialOrder(t *testing.T) {
	client, err := NewClient(Config{
		CredentialsByHost:  map[string]ProtocolCredentials{"child.example.test": {TransportHTTPS: {Token: "host"}}},
		DefaultCredentials: ProtocolCredentials{TransportHTTPS: {Token: "default"}},
		CredentialForRepository: func(Repository) (Credential, error) {
			t.Fatal("configured child consulted resolver")
			return Credential{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var tokens []string
	state := submoduleCloneState{client: client, ctx: context.Background(), cloneRepository: func(ctx context.Context, repo Repository, request CloneRequest, credential Credential) (CloneResult, error) {
		tokens = append(tokens, credential.Token)
		if credential.Token == "host" {
			return CloneResult{}, gittransport.ErrAuthenticationRequired
		}
		return CloneResult{Repository: repo, Commit: request.Commit}, nil
	}}
	result, err := state.cloneChild(submoduleCheckout{URL: "https://child.example.test/group/repo.git", Commit: "pinned"}, "unused")
	if err != nil || result.Commit != "pinned" || !reflect.DeepEqual(tokens, []string{"host", "default"}) {
		t.Fatalf("configured child attempts = %v, commit=%q error=%v", tokens, result.Commit, err)
	}
}
