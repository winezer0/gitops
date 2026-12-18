package gitops

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	gitTransport "github.com/go-git/go-git/v5/plumbing/transport"
	sharedproxy "github.com/winezer0/processkit/proxy"
)

// gitSuffixCandidate is considered only after a remote reference failure.
func gitSuffixCandidate(repository Repository, err error) string {
	if err == nil {
		return ""
	}
	if repository.Transport == TransportSSH {
		// Retry only an explicit remote repository rejection, never local file,
		// authentication, host-key, or transport failures.
		if !errors.Is(err, gitTransport.ErrRepositoryNotFound) || strings.HasSuffix(strings.ToLower(repository.Path), ".git") {
			return ""
		}
		if !strings.Contains(repository.URL, "://") {
			return repository.URL + ".git"
		}
	} else if repository.Transport != TransportHTTP && repository.Transport != TransportHTTPS {
		return ""
	}
	kind := errorKind(err)
	if kind != ErrorNotFound && kind != ErrorInternal {
		return ""
	}
	parsed, parseErr := url.Parse(repository.URL)
	if parseErr != nil || strings.HasSuffix(strings.ToLower(parsed.Path), ".git") {
		return ""
	}
	parsed.Path += ".git"
	return parsed.String()
}

func (client *Client) probeWithSuffix(ctx context.Context, repository Repository, request ProbeRequest, credential Credential, proxyPolicy sharedproxy.Policy) (ProbeResult, Repository, Credential, error) {
	started := time.Now()
	timeout := client.requestTimeout(request.Timeout)
	result, err := (goGitEngine{config: client.config}).Probe(ctx, repository, request, credential, timeout, proxyPolicy)
	if candidate := gitSuffixCandidate(repository, err); candidate != "" && ctx.Err() == nil {
		alternate, alternateCredential, prepareErr := client.prepare(ctx, candidate, request.Credential)
		if prepareErr == nil {
			alternateResult, alternateErr := (goGitEngine{config: client.config}).Probe(ctx, alternate, request, alternateCredential, timeout, proxyPolicy)
			repository, credential, result, err = alternate, alternateCredential, alternateResult, alternateErr
			if alternateErr == nil {
				result.Diagnostic = &Diagnostic{Code: "git_repository_suffix_applied", Phase: "reference_lookup", Message: "Repository references were found after adding the .git suffix.", Recommendation: "Use the verified repository URL shown in this result.", Host: repository.Host, Transport: repository.Transport, Duration: time.Since(started), Timeout: timeout}
			}
		}
	}
	return result, repository, credential, err
}

func (client *Client) cloneWithSuffix(ctx context.Context, repository Repository, request CloneRequest, credential Credential) (CloneResult, Repository, Credential, error) {
	result, err := client.clone(ctx, repository, request, credential)
	if candidate := gitSuffixCandidate(repository, err); candidate != "" && ctx.Err() == nil {
		if clearErr := clearStagingDirectory(request.Destination); clearErr == nil {
			alternate, alternateCredential, prepareErr := client.prepare(ctx, candidate, request.Credential)
			if prepareErr == nil {
				alternateResult, alternateErr := client.clone(ctx, alternate, request, alternateCredential)
				repository, credential, result, err = alternate, alternateCredential, alternateResult, alternateErr
			}
		} else {
			err = clearErr
		}
	}
	return result, repository, credential, err
}
