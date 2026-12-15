package gitops

import (
	"context"
	"net/http"

	"github.com/go-git/go-git/v5/plumbing/transport"
	transportclient "github.com/go-git/go-git/v5/plumbing/transport/client"
	gitHTTP "github.com/go-git/go-git/v5/plumbing/transport/http"
)

const gitOpsHTTPProtocolPrefix = "gitops+"

type gitHTTPRedirectPolicyKey struct{}

type gitHTTPRedirectPolicy struct {
	allowedHosts []string
	validateHost func(context.Context, string) error
	originScheme string
}

type gitOpsHTTPClient struct {
	delegate transport.Transport
	protocol string
}

func init() {
	delegate := gitHTTP.NewClientWithOptions(&http.Client{
		Transport:     http.DefaultTransport,
		CheckRedirect: validateGitHTTPRedirect,
	}, &gitHTTP.ClientOptions{RedirectPolicy: gitHTTP.FollowInitialRedirects})
	for _, protocol := range []string{TransportHTTP, TransportHTTPS} {
		transportclient.InstallProtocol(gitOpsHTTPProtocolPrefix+protocol, gitOpsHTTPClient{delegate: delegate, protocol: protocol})
	}
}

func (client gitOpsHTTPClient) NewUploadPackSession(endpoint *transport.Endpoint, auth transport.AuthMethod) (transport.UploadPackSession, error) {
	return client.delegate.NewUploadPackSession(httpEndpoint(endpoint, client.protocol), auth)
}

func (client gitOpsHTTPClient) NewReceivePackSession(endpoint *transport.Endpoint, auth transport.AuthMethod) (transport.ReceivePackSession, error) {
	return client.delegate.NewReceivePackSession(httpEndpoint(endpoint, client.protocol), auth)
}

func httpEndpoint(endpoint *transport.Endpoint, protocol string) *transport.Endpoint {
	if endpoint == nil {
		return nil
	}
	copy := *endpoint
	copy.Protocol = protocol
	return &copy
}

func withGitHTTPRedirectPolicy(ctx context.Context, config Config, originScheme string) context.Context {
	return context.WithValue(ctx, gitHTTPRedirectPolicyKey{}, gitHTTPRedirectPolicy{
		allowedHosts: append([]string(nil), config.AllowedHosts...),
		validateHost: config.ValidateHost,
		originScheme: originScheme,
	})
}

func validateGitHTTPRedirect(request *http.Request, _ []*http.Request) error {
	if request == nil || request.URL == nil || request.URL.User != nil || request.URL.Hostname() == "" {
		return ErrHostNotAllowed
	}
	policy, ok := request.Context().Value(gitHTTPRedirectPolicyKey{}).(gitHTTPRedirectPolicy)
	if !ok {
		return ErrHostNotAllowed
	}
	if request.URL.Scheme != TransportHTTPS && !(policy.originScheme == TransportHTTP && request.URL.Scheme == TransportHTTP) {
		return ErrHostNotAllowed
	}
	host := normalizedURLHost(request.URL)
	if err := ValidateHost(host, policy.allowedHosts); err != nil {
		return err
	}
	if policy.validateHost != nil {
		return policy.validateHost(request.Context(), host)
	}
	return nil
}
