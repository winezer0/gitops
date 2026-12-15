package gitops

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// The HTTPS client stalls during its handshake while SSH on the same address
// serves real Git references. This reproduces discovery succeeding independently
// of an HTTPS connection which cannot complete.
type concurrentSSHListener struct {
	net.Listener
	accepted chan net.Conn
	done     chan struct{}
	once     sync.Once
}

func (listener *concurrentSSHListener) Accept() (net.Conn, error) {
	select {
	case conn := <-listener.accepted:
		return conn, nil
	case <-listener.done:
		return nil, net.ErrClosed
	}
}

func (listener *concurrentSSHListener) Close() error {
	listener.once.Do(func() { close(listener.done); _ = listener.Listener.Close() })
	return nil
}

type bufferedProbeConn struct {
	net.Conn
	reader *bufio.Reader
}

func (conn bufferedProbeConn) Read(value []byte) (int, error) { return conn.reader.Read(value) }

func newConcurrentSSHListener(t *testing.T) (*concurrentSSHListener, <-chan struct{}) {
	t.Helper()
	disableHTTPProxyEnvironment(t)
	physical, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := &concurrentSSHListener{Listener: physical, accepted: make(chan net.Conn), done: make(chan struct{})}
	t.Cleanup(func() { _ = listener.Close() })
	httpsStarted := make(chan struct{})
	var started sync.Once
	go func() {
		for {
			conn, err := physical.Accept()
			if err != nil {
				return
			}
			go routeConcurrentProbeConnection(listener, conn, func() { started.Do(func() { close(httpsStarted) }) })
		}
	}()
	return listener, httpsStarted
}

func routeConcurrentProbeConnection(listener *concurrentSSHListener, conn net.Conn, httpsStarted func()) {
	reader := bufio.NewReader(conn)
	header, err := reader.Peek(1)
	if err != nil {
		_ = conn.Close()
		return
	}
	if header[0] == 0x16 {
		httpsStarted()
		_, _ = io.Copy(io.Discard, reader)
		_ = conn.Close()
		return
	}
	select {
	case listener.accepted <- bufferedProbeConn{Conn: conn, reader: reader}:
	case <-listener.done:
		_ = conn.Close()
	}
}

func TestConcurrentProbeSharesDeadlineAndCancellation(t *testing.T) {
	for _, cancelParent := range []bool{false, true} {
		t.Run(map[bool]string{false: "deadline", true: "parent cancellation"}[cancelParent], func(t *testing.T) {
			server, started, ca := newBlockingLocalGitServer(t)
			defer server.Close()
			client, err := NewClient(Config{CABundle: ca, ProbeTransportsFor: func(Repository) ([]string, error) { return []string{TransportHTTPS}, nil }})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if cancelParent {
				go func() { <-started; cancel() }()
			}
			result, err := client.Probe(ctx, ProbeRequest{URL: strings.TrimPrefix(server.URL, "https://") + "/repo.git", Timeout: 200 * time.Millisecond})
			want := context.DeadlineExceeded
			if cancelParent {
				want = context.Canceled
			}
			if !errors.Is(err, want) || len(result.Attempts) != 1 || result.Attempts[0].Succeeded {
				t.Fatalf("result=%#v err=%v", result, err)
			}
		})
	}
}

func TestConcurrentProbeValidatesPolicyBeforeResolvingCredentials(t *testing.T) {
	calls := 0
	client, err := NewClient(Config{AllowedHosts: []string{"allowed.example"}, CredentialForRepository: func(Repository) (Credential, error) { calls++; return Credential{}, nil }, ProbeTransportsFor: func(Repository) ([]string, error) { calls++; return []string{TransportHTTPS}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Probe(context.Background(), ProbeRequest{URL: "denied.example/repo"})
	if !errors.Is(err, ErrHostNotAllowed) || calls != 0 {
		t.Fatalf("err=%v callbacks=%d", err, calls)
	}
}

func TestDiscoveryCandidatesPreservePortsAndEscapedPaths(t *testing.T) {
	base, err := ParseURL("https://git.example:8443/team/a%20b.git")
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := discoveryCandidates(base, []string{TransportHTTPS, TransportSSH, TransportHTTP})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://git.example:8443/team/a%20b.git", "ssh://git@git.example:8443/team/a%20b.git", "http://git.example:8443/team/a%20b.git"}
	for index, candidate := range candidates {
		if candidate.URL != want[index] {
			t.Fatalf("candidate=%s want=%s", candidate.URL, want[index])
		}
	}
	for _, invalid := range [][]string{nil, {TransportHTTPS, TransportHTTPS}, {"file"}} {
		if _, err := discoveryCandidates(base, invalid); err == nil {
			t.Fatalf("accepted transports %v", invalid)
		}
	}
}

func TestDiscoveryCredentialsRemainProtocolSpecific(t *testing.T) {
	https := &Credential{Token: "https-secret", HTTPTransport: TransportHTTPS}
	if discoveryCredential(https, TransportHTTP) != nil || discoveryCredential(https, TransportSSH) != nil {
		t.Fatal("HTTPS secret was routed to another protocol")
	}
	if got := discoveryCredential(https, TransportHTTPS); got == nil || got.Token != https.Token {
		t.Fatal("HTTPS credential was lost")
	}
}

func TestProbeLimiterReleasesCanceledWaitersAndIdleHosts(t *testing.T) {
	limiter := newProbeLimiter(1, 1)
	release, err := limiter.acquire(context.Background(), "git.example")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := limiter.acquire(ctx, "git.example"); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter err=%v", err)
	}
	release()
	release()
	if len(limiter.hosts) != 0 || len(limiter.global) != 0 {
		t.Fatal("limiter leaked a host or slot")
	}
}
