package gitops

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOrderedDiscoveryPlan(t *testing.T) {
	for _, test := range []struct {
		name, input string
		want        []string
	}{
		{"HTTPS first", "https://git.example.test/team/repo", []string{TransportHTTPS, TransportSSH}},
		{"SSH first", "ssh://git@git.example.test/team/repo", []string{TransportSSH, TransportHTTPS}},
		{"shorthand", "git.example.test/team/repo", []string{TransportHTTPS, TransportSSH}},
		{"explicit HTTP", "http://git.example.test/team/repo", []string{TransportHTTP}},
		{"custom port", "https://git.example.test:8443/team/repo", []string{TransportHTTPS}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, err := NewClient(Config{DiscoverTransports: true})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := client.PlanCredentials(test.input)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, candidate := range plan {
				got = append(got, candidate.Transport)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %v want %v", got, test.want)
			}
		})
	}
}

func TestOrderedDiscoveryExecution(t *testing.T) {
	for _, test := range []struct {
		name       string
		first      error
		configured bool
		want       int
	}{
		{"success stops", nil, false, 1},
		{"authentication retries", &OperationError{Kind: ErrorAuthentication}, false, 2},
		{"network retries", &OperationError{Kind: ErrorNetwork}, false, 2},
		{"trust stops", ErrSSHHostKeyChanged, false, 1},
		{"proxy stops", ErrProxy, false, 1},
		{"TLS stops", &OperationError{Kind: ErrorNetwork, Cause: x509.UnknownAuthorityError{}}, false, 1},
		{"wrapped trust stops", &OperationError{Kind: ErrorNetwork, Cause: ErrSSHHostKeyChanged}, false, 1},
		{"ref stops", ErrInvalidReference, false, 1},
		{"configured never uses local", &OperationError{Kind: ErrorAuthentication}, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := Config{DiscoverTransports: true, DiscoverSSHKeys: true}
			if test.configured {
				config.DefaultCredentials = ProtocolCredentials{TransportHTTPS: {Token: "test-token"}}
			}
			client, err := NewClient(config)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			_, attempts, err := executeCredentialPlan(context.Background(), credentialExecution{Client: client, URL: "https://git.example.test/team/repo", Timeout: time.Second}, func(ctx context.Context, inner *Client, candidate CredentialAttempt) (int, error) {
				calls++
				if inner.config.DiscoverTransports || inner.config.FallbackGitTransportOnAuthFailure || inner.config.ProbeTransportsFor != nil {
					t.Fatal("nested retry policy enabled")
				}
				if test.configured && inner.config.DiscoverSSHKeys {
					t.Fatal("configured identity uses local discovery")
				}
				if calls == 1 {
					return 0, test.first
				}
				return 1, nil
			})
			for _, attempt := range attempts {
				if attempt.CredentialSource == "" {
					t.Fatal("credential source missing")
				}
			}
			if calls != test.want || len(attempts) != test.want {
				t.Fatalf("calls=%d attempts=%d error=%v", calls, len(attempts), err)
			}
			if test.want == 2 && err != nil {
				t.Fatal(err)
			}
			if test.want == 1 && test.first != nil && !errors.Is(err, test.first) {
				t.Fatalf("lost cause: %v", err)
			}
		})
	}
}

func TestOrderedDiscoveryExhaustionAndCancellation(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			client, err := NewClient(Config{DiscoverTransports: true})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			rejection := &OperationError{Kind: ErrorAuthentication, Diagnostic: &Diagnostic{Code: "credential_rejected", Message: "Access denied."}}
			_, attempts, err := executeCredentialPlan(ctx, credentialExecution{Client: client, URL: "https://git.example.test/team/repo", Timeout: time.Second}, func(ctx context.Context, _ *Client, candidate CredentialAttempt) (int, error) {
				calls++
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing total deadline")
				}
				if canceled {
					cancel()
					return 0, context.Canceled
				}
				return 0, rejection
			})
			if canceled {
				if calls != 1 || !errors.Is(err, context.Canceled) {
					t.Fatalf("calls=%d error=%v", calls, err)
				}
			} else {
				var operation *OperationError
				if calls != 2 || len(attempts) != 2 || !errors.Is(err, rejection) || !errors.As(err, &operation) || !strings.Contains(operation.Diagnostic.Message, "2 credential attempt(s)") || !strings.Contains(operation.Diagnostic.Message, "https") || !strings.Contains(operation.Diagnostic.Message, "ssh") {
					t.Fatalf("attempts=%v error=%v", attempts, err)
				}
			}
		})
	}
}
