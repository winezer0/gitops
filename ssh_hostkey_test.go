package gitops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skeema/knownhosts"
	"golang.org/x/crypto/ssh"
)

func TestUnknownSSHHostKeyIsRejectedBeforeAuthentication(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal("failed to start the local SSH test server")
	}
	defer listener.Close()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("failed to generate the local SSH host key")
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal("failed to prepare the local SSH host key")
	}
	_, userPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("failed to generate the local SSH user key")
	}
	userKey, err := ssh.MarshalPrivateKey(userPrivate, "test")
	if err != nil {
		t.Fatal("failed to encode the local SSH user key")
	}
	var authenticationAttempts atomic.Int32
	serverConfig := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
		authenticationAttempts.Add(1)
		return nil, errors.New("test server rejects user authentication")
	}}
	serverConfig.AddHostKey(signer)
	serverResult := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			serverResult <- acceptErr
			return
		}
		defer connection.Close()
		_, channels, requests, handshakeErr := ssh.NewServerConn(connection, serverConfig)
		if handshakeErr != nil {
			serverResult <- handshakeErr
			return
		}
		go ssh.DiscardRequests(requests)
		for channel := range channels {
			_ = channel.Reject(ssh.Prohibited, "no Git service is configured")
		}
		serverResult <- nil
	}()

	home := t.TempDir()
	sshDirectory := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDirectory, 0o700); err != nil {
		t.Fatal("failed to prepare the isolated SSH home")
	}
	if err := os.WriteFile(filepath.Join(sshDirectory, "config"), nil, 0o600); err != nil {
		t.Fatal("failed to prepare isolated SSH configuration")
	}
	if err := os.WriteFile(filepath.Join(sshDirectory, "known_hosts"), nil, 0o600); err != nil {
		t.Fatal("failed to prepare empty known-hosts file")
	}
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
		t.Setenv("HOMEDRIVE", filepath.VolumeName(home))
		t.Setenv("HOMEPATH", strings.TrimPrefix(home, filepath.VolumeName(home)))
	}

	client, err := NewClient(Config{
		AllowedHosts:       []string{listener.Addr().String()},
		SSHKnownHostsFiles: []string{filepath.Join(sshDirectory, "known_hosts")},
		CredentialForRepository: func(Repository) (Credential, error) {
			return Credential{SSHPrivateKey: pem.EncodeToMemory(userKey)}, nil
		},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal("failed to create SSH test client")
	}
	url := "ssh://git@" + listener.Addr().String() + "/team/private.git"
	_, probeErr := client.Probe(context.Background(), ProbeRequest{URL: url})
	if ErrorCode(probeErr) != string(ErrorAuthentication) {
		t.Fatalf("unknown-host-key error code = %s, want %s", ErrorCode(probeErr), ErrorAuthentication)
	}
	select {
	case handshakeErr := <-serverResult:
		if handshakeErr == nil {
			t.Fatal("SSH handshake succeeded despite an empty known-hosts file")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("local SSH server did not observe the host-key exchange")
	}
	if attempts := authenticationAttempts.Load(); attempts != 0 {
		t.Fatalf("server received %d user-authentication attempts before host-key approval", attempts)
	}
}

// TestSSHTrustOnFirstUsePersistsAndRejectsChanges checks concurrent first trust and later verification.
func TestSSHTrustOnFirstUsePersistsAndRejectsChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh", "known_hosts")
	first := newSSHHostTestKey(t)
	changed := newSSHHostTestKey(t)
	host := "git.example.test:2222"
	remote := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 2222}
	callback, err := (Config{SSHTrustOnFirstUseFile: path}).sshHostKeyCallback(nil)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if checkErr := callback(host, remote, first); checkErr != nil {
				t.Errorf("first-use callback: %v", checkErr)
			}
		}()
	}
	workers.Wait()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := knownhosts.Line([]string{host}, first) + "\n"
	if string(contents) != want {
		t.Fatalf("persisted known_hosts = %q, want %q", contents, want)
	}
	reloaded, err := (Config{SSHTrustOnFirstUseFile: path}).sshHostKeyCallback(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reloaded(host, remote, first); err != nil {
		t.Fatalf("saved host key rejected: %v", err)
	}
	if err := reloaded(host, remote, changed); !errors.Is(err, ErrSSHHostKeyChanged) {
		t.Fatalf("changed host key error = %v, want %v", err, ErrSSHHostKeyChanged)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != want {
		t.Fatalf("known_hosts changed after rejection: %q, %v", after, err)
	}
}

// TestSSHTrustOnFirstUseFailsClosedWhenPersistenceFails checks the persistence boundary.
func TestSSHTrustOnFirstUseFailsClosedWhenPersistenceFails(t *testing.T) {
	path := t.TempDir()
	callback, err := (Config{SSHTrustOnFirstUseFile: path}).sshHostKeyCallback(nil)
	if err != nil {
		t.Fatal(err)
	}
	err = callback("git.example.test:22", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}, newSSHHostTestKey(t))
	if !errors.Is(err, ErrSSHHostKeyStoreFailed) {
		t.Fatalf("persistence error = %v, want %v", err, ErrSSHHostKeyStoreFailed)
	}
}

// TestSSHHostKeyFailureDiagnostics checks stable host trust error codes.
func TestSSHHostKeyFailureDiagnostics(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		code string
	}{
		{name: "changed", err: ErrSSHHostKeyChanged, code: "git_ssh_host_key_changed"},
		{name: "unknown", err: ErrSSHHostKeyNotTrusted, code: "git_ssh_host_key_unknown"},
		{name: "store failed", err: ErrSSHHostKeyStoreFailed, code: "git_ssh_host_key_store_failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			diagnostic := diagnosticForError(test.err, "reference_lookup", Repository{Transport: "ssh"}, "", time.Second, time.Millisecond)
			if diagnostic.Code != test.code || diagnostic.Phase != "host_key_validation" || diagnostic.Message == "" || diagnostic.Recommendation == "" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

// TestSSHTrustOnFirstUseRespectsExistingUserTrust checks prior user trust precedence.
func TestSSHTrustOnFirstUseRespectsExistingUserTrust(t *testing.T) {
	directory := t.TempDir()
	userFile := filepath.Join(directory, "user_known_hosts")
	trustFile := filepath.Join(directory, "app_known_hosts")
	trustedKey := newSSHHostTestKey(t)
	otherKey := newSSHHostTestKey(t)
	if err := os.WriteFile(userFile, []byte(knownhosts.Line([]string{"git.example.test:22"}, trustedKey)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_KNOWN_HOSTS", userFile)
	callback, err := (Config{UseUserSSHKnownHosts: true, SSHTrustOnFirstUseFile: trustFile}).sshHostKeyCallback(nil)
	if err != nil {
		t.Fatal(err)
	}
	remote := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}
	if err := callback("git.example.test:22", remote, otherKey); !errors.Is(err, ErrSSHHostKeyChanged) {
		t.Fatalf("changed user-trusted key error = %v, want %v", err, ErrSSHHostKeyChanged)
	}
	if _, err := os.Stat(trustFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("application trust file created for changed key: %v", err)
	}
	if err := callback("new.example.test:22", remote, otherKey); err != nil {
		t.Fatalf("new host rejected: %v", err)
	}
	contents, err := os.ReadFile(trustFile)
	if err != nil || string(contents) != knownhosts.Line([]string{"new.example.test:22"}, otherKey)+"\n" {
		t.Fatalf("new host key = %q, %v", contents, err)
	}
}

// newSSHHostTestKey generates a host key for isolated SSH trust tests.
func newSSHHostTestKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
