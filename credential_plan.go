package gitops

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
)

const (
	CredentialSourceHost    = "host configuration"
	CredentialSourceDefault = "default configuration"
	CredentialSourceLocal   = "local discovery or anonymous access"
)

// CredentialAttempt describes a configured identity or the unconfigured discovery path.
type CredentialAttempt struct {
	URL        string
	Transport  string
	Credential *Credential
	Source     string
}

// PlanCredentials returns configured host identities before defaults. It validates
// URL syntax and host policy but never reads local SSH files or contacts a remote.
// Returned credentials contain secrets and must not be logged. A nil Credential
// denotes the resolver/local-discovery path when no scoped identity applies.
func (client *Client) PlanCredentials(raw string) ([]CredentialAttempt, error) {
	config := client.config
	input := strings.TrimSpace(raw)
	repository, err := ParseURL(input)
	if err != nil {
		return nil, err
	}
	if err := client.allowHost(repository.Host); err != nil {
		return nil, err
	}
	protocols := []string{repository.Transport, TransportHTTPS, TransportSSH}
	shorthand := !strings.Contains(input, "://") && !strings.Contains(input, "@")
	if shorthand {
		protocols = append(protocols, TransportHTTP)
	}
	type scope struct {
		credentials ProtocolCredentials
		source      string
	}
	scopes := []scope{}
	for _, host := range []string{normalizeHost(repository.Host), credentialHostname(repository.Host)} {
		for configuredHost, credentials := range config.CredentialsByHost {
			if normalizeHost(configuredHost) == host {
				scopes = append(scopes, scope{credentials, CredentialSourceHost})
			}
		}
		if credentialHostname(repository.Host) == normalizeHost(repository.Host) {
			break
		}
	}
	scopes = append(scopes, scope{config.DefaultCredentials, CredentialSourceDefault})
	var attempts []CredentialAttempt
	var conversionErrors []string
	seen := []CredentialAttempt{}
	selectedProtocols := make(map[string]bool)
	configured := false
	for _, scope := range scopes {
		for _, credential := range scope.credentials {
			configured = configured || credentialHasSecret(credential)
		}
		for _, protocol := range protocols {
			credential, ok := scope.credentials[protocol]
			if !ok || containsCredential(seen, credential, protocol) || !credentialSupports(credential, protocol) {
				continue
			}
			if config.StrictCredentialScopes && selectedProtocols[protocol] {
				continue
			}
			selectedProtocols[protocol] = true
			candidateURL, convertErr := credentialURL(repository, protocol)
			if shorthand && protocol == TransportHTTP {
				candidateURL, convertErr = strings.Replace(repository.URL, "https://", "http://", 1), nil
			}
			if convertErr != nil {
				conversionErrors = append(conversionErrors, convertErr.Error())
				continue
			}
			converted := credential
			attempts = append(attempts, CredentialAttempt{candidateURL, protocol, &converted, scope.source})
			seen = append(seen, attempts[len(attempts)-1])
		}
	}
	if len(attempts) != 0 {
		return attempts, nil
	}
	if configured {
		return nil, fmt.Errorf("%w: configured credentials cannot be applied to this repository URL; use an explicit matching protocol URL. %s", ErrCredentialNotConfigured, strings.Join(conversionErrors, "; "))
	}
	if config.DiscoverTransports {
		return client.localTransportPlan(repository)
	}
	return []CredentialAttempt{{URL: input, Transport: repository.Transport, Source: CredentialSourceLocal}}, nil
}

func credentialSupports(credential Credential, transport string) bool {
	if transport == TransportSSH {
		return len(credential.SSHPrivateKey) != 0 || credential.SSHPrivateKeyPath != ""
	}
	return credential.Token != "" || credential.Password != ""
}

// credentialURL preserves the host and repository path. Cross-protocol custom
// ports require an explicit URL rather than guessing the other service's port.
func credentialURL(repository Repository, transport string) (string, error) {
	if repository.Transport == string(transport) {
		return repository.URL, nil
	}
	parsed, err := url.Parse("ssh://" + repository.Host)
	if err != nil {
		return "", err
	}
	if parsed.Port() != "" && !defaultGitPort(repository.Transport, parsed.Port()) {
		return "", fmt.Errorf("cannot convert %s port %s to %s automatically", repository.Transport, parsed.Port(), transport)
	}
	host := parsed.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	converted := url.URL{Scheme: string(transport), Host: host, Path: "/" + strings.TrimPrefix(repository.Path, "/")}
	if transport == TransportSSH {
		converted.User = url.User("git")
	}
	return converted.String(), nil
}

func defaultGitPort(transport, port string) bool {
	return transport == TransportSSH && port == "22" || transport == TransportHTTPS && port == "443" || transport == TransportHTTP && port == "80"
}

func credentialHostname(host string) string {
	parsed, err := url.Parse("ssh://" + host)
	if err != nil || parsed.Hostname() == "" {
		return normalizeHost(host)
	}
	return normalizeHost(parsed.Hostname())
}

func containsCredential(values []CredentialAttempt, candidate Credential, protocol string) bool {
	for _, value := range values {
		if value.Transport == protocol && reflect.DeepEqual(*value.Credential, candidate) {
			return true
		}
	}
	return false
}

// resolveCredential prevents a resolver's HTTP-only identity from suppressing
// SSH discovery. Explicit request identities are intentionally not rewritten.
func (client *Client) resolveCredential(repository Repository) (Credential, error) {
	credential, err := client.config.CredentialForRepository(repository)
	if repository.Transport == TransportSSH && len(credential.SSHPrivateKey) == 0 && credential.SSHPrivateKeyPath == "" {
		credential.Token, credential.Password = "", ""
	}
	return credential, err
}

func validateCredentialScopes(config Config) error {
	seenHosts := make(map[string]bool)
	for host, credentials := range config.CredentialsByHost {
		parsed, err := url.Parse("ssh://" + host)
		key := normalizeHost(host)
		if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || seenHosts[key] {
			return fmt.Errorf("%w: invalid or duplicate credential host %q", ErrInvalidURL, host)
		}
		seenHosts[key] = true
		if err := validateProtocolCredentials(credentials); err != nil {
			return err
		}
	}
	return validateProtocolCredentials(config.DefaultCredentials)
}

func validateProtocolCredentials(credentials ProtocolCredentials) error {
	for protocol, credential := range credentials {
		if protocol != TransportHTTP && protocol != TransportHTTPS && protocol != TransportSSH {
			return fmt.Errorf("%w: credential transport %q", ErrUnsupportedTransport, protocol)
		}
		if credentialHasSecret(credential) && !credentialSupports(credential, protocol) {
			return fmt.Errorf("%w: credential does not support %s", ErrCredentialNotConfigured, protocol)
		}
		if len(credential.SSHPrivateKey) > 0 && credential.SSHPrivateKeyPath != "" {
			return fmt.Errorf("%w: SSH key bytes and path are mutually exclusive", ErrInvalidLocalRequest)
		}
		if err := validateHTTPTransport(credential); err != nil {
			return err
		}
	}
	return nil
}

// localTransportPlan preserves input protocol priority and never guesses custom ports.
func (client *Client) localTransportPlan(repository Repository) ([]CredentialAttempt, error) {
	protocols := []string{TransportHTTPS, TransportSSH}
	if client.config.ProbeTransportsFor != nil {
		var err error
		protocols, err = client.config.ProbeTransportsFor(repository)
		if err != nil {
			return nil, err
		}
	}
	if repository.Transport == TransportHTTP {
		protocols = []string{TransportHTTP}
	}
	ordered := append([]string{repository.Transport}, protocols...)
	seen := make(map[string]bool)
	var plan []CredentialAttempt
	for _, protocol := range ordered {
		if seen[protocol] {
			continue
		}
		seen[protocol] = true
		if protocol != TransportHTTPS && protocol != TransportSSH && protocol != TransportHTTP {
			return nil, ErrUnsupportedTransport
		}
		candidateURL, err := credentialURL(repository, protocol)
		if err != nil {
			continue
		}
		plan = append(plan, CredentialAttempt{URL: candidateURL, Transport: protocol, Source: CredentialSourceLocal})
	}
	return plan, nil
}
