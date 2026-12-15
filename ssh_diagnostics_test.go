package gitops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"golang.org/x/crypto/ssh"
)

func TestSSHReferenceFailureTransport(t *testing.T) {
	for _, test := range []struct {
		name, message, code string
		hang                bool
	}{
		{"missing repository", "remote: The project you were looking for could not be found.", "repository_not_found", false},
		{"unknown failure", "remote: internal server error", "git_remote_failed", false},
		{"timeout", "", "git_probe_timeout", true},
		{"canceled", "", "git_operation_canceled", true},
		{"large stderr", strings.Repeat("banner\n", 16000) + "remote: The project you were looking for could not be found.", "repository_not_found", false},
		{"no exit status", "remote: The project you were looking for could not be found.", "repository_not_found", false},
		{"exec rejected", "", "git_remote_failed", false},
		{"concurrent close", "", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			_, private, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			signer, err := ssh.NewSignerFromKey(private)
			if err != nil {
				t.Fatal(err)
			}
			config := &ssh.ServerConfig{NoClientAuth: true}
			config.AddHostKey(signer)
			done := make(chan struct{})
			started := make(chan struct{})
			go func() {
				defer close(done)
				connection, err := listener.Accept()
				if err != nil {
					return
				}
				defer connection.Close()
				_, channels, requests, err := ssh.NewServerConn(connection, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					defer channel.Close()
					for request := range requests {
						if request.Type != "exec" {
							_ = request.Reply(false, nil)
							continue
						}
						if test.name == "exec rejected" {
							_ = request.Reply(false, nil)
							return
						}
						_ = request.Reply(true, nil)
						close(started)
						if test.hang {
							for range requests {
							}
							return
						}
						_, _ = channel.Stderr().Write([]byte(test.message))
						if test.name == "no exit status" {
							_ = channel.CloseWrite()
							for range requests {
							}
							return
						}
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
						return
					}
				}
			}()
			host, port, _ := net.SplitHostPort(listener.Addr().String())
			endpoint := "ssh://git@" + net.JoinHostPort(host, port) + "/team/missing.git"
			// Test the transport directly so local key discovery is not required by this fixture.
			parsedEndpoint, err := transport.NewEndpoint(endpoint)
			if err != nil {
				t.Fatal(err)
			}
			session := &goGitSSHSession{endpoint: parsedEndpoint, auth: &goGitSSHAuth{timeout: time.Second, clientConfig: &ssh.ClientConfig{User: "git", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey())}}}
			t.Cleanup(func() { _ = session.Close() })
			closeDone := make(chan struct{})
			if test.name == "concurrent close" {
				go func() { defer close(closeDone); <-started; _ = session.Close() }()
			}
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			if test.code == "git_operation_canceled" {
				timer := time.AfterFunc(50*time.Millisecond, cancel)
				defer timer.Stop()
			}
			_, operationError := session.AdvertisedReferencesContext(ctx)
			if operationError == nil {
				t.Fatal("expected reference read failure")
			}
			if test.name == "no exit status" && ctx.Err() != nil {
				t.Fatal("decoder failure waited for remote timeout")
			}
			diagnostic := diagnosticForError(operationError, "reference_lookup", Repository{Transport: TransportSSH}, "", time.Second, 0)
			if test.code != "" && diagnostic.Code != test.code {
				t.Fatalf("code = %s, error = %v", diagnostic.Code, operationError)
			}
			if test.code == "git_probe_timeout" && !errors.Is(operationError, context.DeadlineExceeded) {
				t.Fatalf("deadline lost: %v", operationError)
			}
			if test.code == "git_operation_canceled" && !errors.Is(operationError, context.Canceled) {
				t.Fatalf("cancellation lost: %v", operationError)
			}
			_ = session.Close()
			if test.name == "concurrent close" {
				if ctx.Err() != nil {
					t.Fatal("Close did not interrupt the reference read")
				}
				select {
				case <-closeDone:
				case <-time.After(time.Second):
					t.Fatal("concurrent Close blocked")
				}
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("SSH server did not stop")
			}
		})
	}
}

func TestSSHRepositoryDiagnosticLive(t *testing.T) {
	url := os.Getenv("GITOPS_DIAGNOSTIC_URL")
	if url == "" {
		t.Skip("set GITOPS_DIAGNOSTIC_URL to run a live read-only probe")
	}
	client, err := NewClient(Config{UseUserSSHKnownHosts: true, DiscoverSSHKeys: true, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.Probe(context.Background(), ProbeRequest{URL: url, Timeout: 10 * time.Second})
	code := ""
	if result.Diagnostic != nil {
		code = result.Diagnostic.Code
	}
	t.Logf("diagnostic=%s error=%v", code, err)
	if want := os.Getenv("GITOPS_DIAGNOSTIC_EXPECT"); want != "" && code != want {
		t.Fatalf("diagnostic = %s, want %s", code, want)
	}
}

func TestSSHRepositoryDiagnostic(t *testing.T) {
	for _, test := range []struct {
		name, message string
		unavailable   bool
	}{
		{"gitlab", "remote: The project you were looking for could not be found.", true},
		{"github", "ERROR: Repository not found.", true},
		{"git", "fatal: path does not appear to be a git repository", true},
		{"authentication", "Permission denied (publickey)", false},
		{"unknown", "unexpected server failure", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var buffer sshDiagnosticBuffer
			_, _ = buffer.Write([]byte(test.message))
			if buffer.repositoryUnavailable() != test.unavailable {
				t.Fatal("incorrect repository classification")
			}
		})
	}
}

func TestSSHDiagnosticBufferBound(t *testing.T) {
	var buffer sshDiagnosticBuffer
	value := []byte(strings.Repeat("x", maximumSSHDiagnosticBytes*2))
	if n, err := buffer.Write(value); n != len(value) || err != nil {
		t.Fatalf("write = %d, %v", n, err)
	}
	if len(buffer.text) != maximumSSHDiagnosticBytes {
		t.Fatal("stderr buffer exceeded limit")
	}
	_, _ = buffer.Write([]byte("repository not found"))
	if !buffer.repositoryUnavailable() {
		t.Fatal("trailing error was not retained")
	}
	if len(buffer.text) != maximumSSHDiagnosticBytes {
		t.Fatal("tail exceeded limit")
	}
}
