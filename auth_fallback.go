package gitops

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	sshFallbackTransport = "https->ssh"
)

func (client *Client) shouldFallbackSSH(repository Repository, credential Credential, err error) bool {
	hasSSHCredential := len(credential.SSHPrivateKey) > 0 || credential.SSHPrivateKeyPath != "" || client.config.DiscoverSSHKeys
	return client.config.FallbackGitTransportOnAuthFailure && (repository.Transport == TransportHTTP || repository.Transport == TransportHTTPS) && hasSSHCredential && errorKind(err) == ErrorAuthentication
}

func (client *Client) prepareSSHFallback(ctx context.Context, repository Repository, explicit ...*Credential) (Repository, Credential, error) {
	sshURL, err := sshFallbackURL(repository)
	if err != nil {
		return Repository{}, Credential{}, err
	}
	if len(explicit) > 0 && explicit[0] != nil {
		credential, err := sshCredentialOnly(*explicit[0])
		if err != nil {
			return Repository{}, Credential{}, err
		}
		return client.prepare(ctx, sshURL, &credential)
	}
	fallbackClient := &Client{config: client.config}
	if resolve := client.config.CredentialForRepository; resolve != nil {
		fallbackClient.config.CredentialForRepository = func(repository Repository) (Credential, error) {
			credential, err := resolve(repository)
			if err != nil {
				return Credential{}, err
			}
			return sshCredentialOnly(credential)
		}
	}
	return fallbackClient.prepare(ctx, sshURL)
}

func (client *Client) shouldFallbackHTTPS(repository Repository, credential Credential, err error) bool {
	hasHTTPSCredential := credential.Token != "" || credential.Password != ""
	kind := errorKind(err)
	return client.config.FallbackGitTransportOnAuthFailure && repository.Transport == "ssh" && hasHTTPSCredential &&
		(kind == ErrorAuthentication || kind == ErrorCredentialMissing)
}

func (client *Client) prepareHTTPSFallback(ctx context.Context, repository Repository, explicit ...*Credential) (Repository, Credential, error) {
	httpsURL, err := httpsFallbackURL(repository, client.configuredFallbackTransport(repository, explicit...))
	if err != nil {
		return Repository{}, Credential{}, err
	}
	if len(explicit) > 0 && explicit[0] != nil {
		credential, err := httpsCredentialOnly(*explicit[0])
		if err != nil {
			return Repository{}, Credential{}, err
		}
		return client.prepare(ctx, httpsURL, &credential)
	}
	return client.prepare(ctx, httpsURL)
}

func (client *Client) configuredFallbackTransport(repository Repository, explicit ...*Credential) string {
	if len(explicit) > 0 && explicit[0] != nil {
		return preferredHTTPTransport(*explicit[0])
	}
	if client.config.CredentialForRepository != nil {
		if credential, err := client.config.CredentialForRepository(repository); err == nil {
			return preferredHTTPTransport(credential)
		}
	}
	return TransportHTTPS
}

func httpsCredentialOnly(credential Credential) (Credential, error) {
	if credential.Token == "" && credential.Password == "" {
		return Credential{}, ErrCredentialNotConfigured
	}
	return Credential{
		Username: credential.Username,
		Password: credential.Password,
		Token:    credential.Token,
		Provider: credential.Provider,
		APIURL:   credential.APIURL,
	}, nil
}

func httpsFallbackURL(repository Repository, scheme ...string) (string, error) {
	if repository.Transport != "ssh" || repository.Host == "" || repository.Path == "" {
		return "", ErrInvalidURL
	}
	parsed, err := url.Parse(repository.URL)
	if err != nil || parsed.Hostname() == "" {
		return "", ErrInvalidURL
	}
	host := parsed.Hostname()
	transport := TransportHTTPS
	if len(scheme) > 0 && scheme[0] == TransportHTTP {
		transport = TransportHTTP
	}
	return (&url.URL{Scheme: transport, Host: host, Path: parsed.Path}).String(), nil
}

func sshCredentialOnly(credential Credential) (Credential, error) {
	if len(credential.SSHPrivateKey) == 0 && credential.SSHPrivateKeyPath == "" {
		return Credential{}, ErrCredentialNotConfigured
	}
	return Credential{
		Username:          credential.Username,
		SSHPrivateKey:     credential.SSHPrivateKey,
		SSHPrivateKeyPath: credential.SSHPrivateKeyPath,
		Passphrase:        credential.Passphrase,
		Provider:          credential.Provider,
	}, nil
}

func sshFallbackURL(repository Repository) (string, error) {
	if (repository.Transport != TransportHTTP && repository.Transport != TransportHTTPS) || repository.Host == "" || repository.Path == "" {
		return "", ErrInvalidURL
	}
	parsed, err := url.Parse(repository.URL)
	if err != nil || parsed.Hostname() == "" {
		return "", ErrInvalidURL
	}
	host := parsed.Hostname()
	if strings.Contains(host, ":") {
		host = net.JoinHostPort(host, "22")
	}
	return (&url.URL{Scheme: "ssh", User: url.User("git"), Host: host, Path: parsed.Path}).String(), nil
}

func fallbackFailure(firstErr, fallbackErr error, repository Repository, ref string, timeout, duration time.Duration) error {
	diagnostic := diagnosticForError(fallbackErr, "ssh_fallback", repository, ref, timeout, duration)
	diagnostic.Code = "git_transport_fallback_failed"
	diagnostic.Transport = repository.Transport + "->ssh"
	diagnostic.Message = strings.ToUpper(repository.Transport) + " authentication was rejected; the SSH fallback also failed. " + diagnostic.Message
	diagnostic.Recommendation = "Check SSH credentials and host-key trust, or configure a valid " + strings.ToUpper(repository.Transport) + " token for this Git host."
	return &OperationError{Kind: errorKind(fallbackErr), Retryable: diagnostic.Retryable, Cause: errors.Join(firstErr, fallbackErr), Diagnostic: &diagnostic}
}

func sshCredentialSource(config Config, credential Credential) string {
	if len(credential.SSHPrivateKey) > 0 || credential.SSHPrivateKeyPath != "" {
		return "configured SSH credential"
	}
	if config.DiscoverSSHKeys {
		return "local SSH config and key discovery"
	}
	return "configured SSH credential"
}

func fallbackSuccessDiagnostic(repository Repository, ref string, timeout, duration time.Duration, credentialSource string) Diagnostic {
	return Diagnostic{
		Code: "git_transport_fallback_succeeded", Phase: "ssh_fallback",
		Message:        strings.ToUpper(repository.Transport) + " authentication was rejected; repository access succeeded over SSH.",
		Recommendation: "SSH credential source: " + credentialSource + ".",
		Host:           limitedDiagnosticText(repository.Host, 255),
		Ref:            limitedDiagnosticText(ref, 256),
		Transport:      repository.Transport + "->ssh",
		Duration:       duration,
		Timeout:        timeout,
	}
}

func httpsFallbackSuccessDiagnostic(repository Repository, ref string, timeout, duration time.Duration, transport string) Diagnostic {
	return Diagnostic{
		Code: "git_transport_fallback_succeeded", Phase: transport + "_fallback",
		Message:        "SSH authentication was rejected; repository access succeeded over " + strings.ToUpper(transport) + ".",
		Recommendation: strings.ToUpper(transport) + " credentials were used for the fallback.",
		Host:           limitedDiagnosticText(repository.Host, 255),
		Ref:            limitedDiagnosticText(ref, 256),
		Transport:      "ssh->" + transport,
		Duration:       duration,
		Timeout:        timeout,
	}
}

func httpsFallbackFailure(firstErr, fallbackErr error, repository Repository, ref string, timeout, duration time.Duration, transport string) error {
	diagnostic := diagnosticForError(fallbackErr, transport+"_fallback", repository, ref, timeout, duration)
	diagnostic.Code = "git_transport_fallback_failed"
	diagnostic.Transport = "ssh->" + transport
	diagnostic.Message = "SSH authentication was rejected; the " + strings.ToUpper(transport) + " fallback also failed. " + diagnostic.Message
	diagnostic.Recommendation = "Check " + strings.ToUpper(transport) + " credentials for this Git host, or configure a valid SSH key."
	return &OperationError{Kind: errorKind(fallbackErr), Retryable: diagnostic.Retryable, Cause: errors.Join(firstErr, fallbackErr), Diagnostic: &diagnostic}
}

func clearStagingDirectory(path string) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func restoreWorkspaceOrigin(path string, repository Repository) error {
	workingCopy, err := goGitOpen(path)
	if err != nil {
		return fmt.Errorf("open fallback checkout: %w", err)
	}
	configuration, err := workingCopy.Config()
	if err != nil {
		return fmt.Errorf("read fallback checkout configuration: %w", err)
	}
	origin := configuration.Remotes["origin"]
	if origin == nil || len(origin.URLs) == 0 {
		return fmt.Errorf("fallback checkout has no origin remote")
	}
	origin.URLs = []string{repository.URL}
	if err := workingCopy.SetConfig(configuration); err != nil {
		return fmt.Errorf("restore fallback checkout origin: %w", err)
	}
	return nil
}
