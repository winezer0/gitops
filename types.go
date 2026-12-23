// Package gitops provides structured Git repository operations.
package gitops

import (
	"context"
	"errors"
	"time"

	sharedproxy "github.com/winezer0/processkit/proxy"
	"golang.org/x/crypto/ssh"
)

var (
	ErrInvalidURL              = errors.New("invalid Git repository URL")
	ErrUnsupportedTransport    = errors.New("unsupported Git transport")
	ErrHostNotAllowed          = errors.New("Git host is not allowed")
	ErrProxy                   = errors.New("Git proxy could not be resolved or is invalid")
	ErrUnsupported             = errors.New("Git operation is unsupported by the selected engine")
	ErrGitUnavailable          = errors.New("system Git is unavailable")
	ErrInvalidReference        = errors.New("invalid Git reference")
	ErrNoReferences            = errors.New("Git remote advertised no readable references")
	ErrCredentialNotConfigured = errors.New("Git credential is not configured for the host")
	ErrCloneSizeLimit          = errors.New("cloned repository exceeds configured size limit")
	// ErrSubmoduleLimit reports that recursive clone exceeded the nesting limit.
	ErrSubmoduleLimit               = errors.New("Git submodule nesting limit exceeded")
	ErrDirtyWorktree                = errors.New("Git worktree has uncommitted changes")
	ErrSSHHostKeyTrustNotConfigured = errors.New("SSH host key trust is not configured")
	ErrSSHHostKeyNotTrusted         = errors.New("SSH host key is not trusted")
	ErrSSHHostKeyChanged            = errors.New("SSH host key changed")
	ErrSSHHostKeyStoreFailed        = errors.New("SSH host key could not be saved")
	ErrCommitUnavailableAtDepth     = errors.New("requested Git commit is unavailable at the requested shallow depth")
	ErrSSHKeyPassphraseMissing      = errors.New("encrypted SSH private key requires a passphrase")
	ErrSSHIdentityLimit             = errors.New("SSH identity candidate limit exceeded")
)

type ErrorKind string

const (
	ErrorInvalidInput          ErrorKind = "invalid_input"
	ErrorHostDenied            ErrorKind = "host_denied"
	ErrorCredentialMissing     ErrorKind = "credential_not_configured"
	ErrorAuthentication        ErrorKind = "authentication"
	ErrorNotFound              ErrorKind = "not_found"
	ErrorInvalidRef            ErrorKind = "invalid_ref"
	ErrorRefUnavailableAtDepth ErrorKind = "ref_unavailable_at_depth"
	ErrorTimeout               ErrorKind = "timeout"
	ErrorCanceled              ErrorKind = "canceled"
	ErrorNetwork               ErrorKind = "network"
	ErrorUnsupported           ErrorKind = "unsupported"
	ErrorResourceLimit         ErrorKind = "resource_limit"
	ErrorWorktreeDirty         ErrorKind = "worktree_dirty"
	ErrorEngineUnavailable     ErrorKind = "engine_unavailable"
	ErrorInternal              ErrorKind = "internal"
)

type OperationError struct {
	Kind       ErrorKind
	Retryable  bool
	Cause      error
	Diagnostic *Diagnostic
}

func (operationError *OperationError) Error() string {
	return string(operationError.Kind)
}

func (operationError *OperationError) Unwrap() error {
	return operationError.Cause
}

type Credential struct {
	Username          string
	Password          string
	Token             string
	SSHPrivateKey     []byte
	SSHPrivateKeyPath string
	Passphrase        string
	Provider          string
	APIURL            string
	// HTTPTransport selects the default HTTP(S) scheme for shorthand URLs and provider APIs. SSH fallback always uses HTTPS.
	// Empty preserves the historical HTTPS default.
	HTTPTransport string
}

const (
	ProviderGitHub = "github"
	ProviderGitLab = "gitlab"
	ProviderGitea  = "gitea"
	ProviderCustom = "custom"
)

type Config struct {
	// SSHPrivateKeyRoot optionally confines explicitly configured key files to this directory.
	// Empty preserves unrestricted explicit paths. Inline keys are unaffected.
	SSHPrivateKeyRoot string

	// CloneProgressInterval limits periodic pack receipt/index notifications.
	// Zero uses three seconds; phase changes and final notifications are immediate.
	CloneProgressInterval time.Duration
	// CredentialsByHost contains protocol-specific identities, tried before defaults.
	CredentialsByHost map[string]ProtocolCredentials
	// DefaultCredentials are tried after host identities. Local discovery is used
	// only when no configured identity exists for the host and defaults.
	DefaultCredentials ProtocolCredentials
	// StrictCredentialScopes selects only the most specific configured scope per
	// protocol (host:port, hostname, then default). Rejected identities never fall
	// through to a broader scope on that protocol. False retains ordered retries.
	StrictCredentialScopes bool
	AllowedHosts           []string
	Timeout                time.Duration
	MaxCloneBytes          int64
	DestinationRoot        string
	// FallbackGitTransportOnAuthFailure enables switching between HTTP(S) and SSH after authentication failures when alternate credentials are available.
	FallbackGitTransportOnAuthFailure bool
	ValidateHost                      func(context.Context, string) error
	// ProxyFor resolves the outbound proxy policy for HTTP Git operations.
	// Inherit must be resolved by the caller before returning a policy. A nil
	// callback uses process proxy environment variables; SSH operations bypass it.
	ProxyFor func(context.Context) (sharedproxy.Policy, error)
	// CABundle contains additional PEM certificates trusted for HTTPS operations.
	CABundle []byte
	// SSHKnownHostsFiles enables strict SSH host-key verification against these files.
	SSHKnownHostsFiles []string
	// UseUserSSHKnownHosts explicitly enables the user's and system's default known_hosts files.
	UseUserSSHKnownHosts bool
	// SSHHostKeyCallback can provide application-managed host-key trust, including pinned keys.
	SSHHostKeyCallback ssh.HostKeyCallback
	// SSHTrustOnFirstUseFile records unknown SSH host keys in this persistent known_hosts file.
	// Existing keys remain subject to strict verification.
	SSHTrustOnFirstUseFile string
	// DiscoverSSHKeys opts into reading the user's SSH config and private-key files.
	DiscoverSSHKeys bool
	// SSHConfigDir overrides the default ~/.ssh directory when SSH identity discovery is enabled.
	SSHConfigDir string
	// SSHKeyPassphraseFor supplies a passphrase for a discovered encrypted private key.
	SSHKeyPassphraseFor func(path string) (string, error)
	// MaxSSHIdentityFiles bounds the number of local key candidates tried; zero uses a default limit.
	MaxSSHIdentityFiles int
	// CredentialForRepository resolves credentials using the normalized repository protocol, host, port, and path.
	CredentialForRepository func(Repository) (Credential, error)
	// DiscoverTransports enables ordered protocol discovery for unconfigured repositories.
	// Probe and Clone share the plan; configured identities never fall through to local identities.
	DiscoverTransports bool
	// ProbeTransportsFor enables concurrent discovery for scheme-less URLs only.
	// Return distinct allowed transports; HTTP must be explicitly included by policy.
	// Each candidate resolves its own credential and never falls back to another transport.
	ProbeTransportsFor func(Repository) ([]string, error)
	// ProbeTimeout bounds automatic discovery before a clone; zero uses 15 seconds.
	ProbeTimeout time.Duration
}

// ProtocolCredentials maps http, https, or ssh to a configured identity.
type ProtocolCredentials map[string]Credential

type Client struct {
	config          Config
	credentialOwner *Client
}

type Repository struct {
	URL       string
	Host      string
	Transport string
	Path      string
}

const (
	TransportHTTP  = "http"
	TransportHTTPS = "https"
	TransportSSH   = "ssh"
)

type ProbeRequest struct {
	URL        string
	Ref        string
	Credential *Credential
	Timeout    time.Duration
	// MaxReferences limits the number of returned references in each category.
	// A non-positive value uses the default limit of 100 per category.
	MaxReferences int
	OnEvent       func(OperationEvent)
}

type Reference struct {
	Name   string
	Type   string
	Commit string
}

type ProbeResult struct {
	Attempts                 []ProbeAttempt
	Repository               Repository
	DefaultBranch            string
	ResolvedRef              string
	ResolvedCommit           string
	References               []Reference
	BranchCount              int
	TagCount                 int
	CheckedAt                time.Time
	Engine                   string
	CommitValidationDeferred bool
	Diagnostic               *Diagnostic
}

// ProbeAttempt describes one discovery candidate without exposing credentials.
type ProbeAttempt struct {
	// CredentialSource identifies the scope, never the credential contents.
	CredentialSource string
	URL              string
	Transport        string
	Succeeded        bool
	Diagnostic       *Diagnostic
}

type CloneRequest struct {
	// AllowPartialCheckout skips Windows-incompatible paths and reports them in CloneResult.
	AllowPartialCheckout bool
	URL                  string
	Ref                  string
	Commit               string
	Credential           *Credential
	Destination          string
	Depth                int
	Timeout              time.Duration
	MaxBytes             int64
	SparsePaths          []string
	ReusePinned          bool
	ReplaceExisting      bool
	// RecurseSubmodules clones child repositories at the commits recorded by the parent.
	RecurseSubmodules bool
	OnProgress        func(ProgressEvent)
	OnEvent           func(OperationEvent)
}

type ProgressEvent struct {
	Engine          string
	Phase           string
	Percent         int
	ReceivedObjects int64
	TotalObjects    int64
	BytesReceived   int64
	BytesPerSecond  int64         // Average pack payload rate since its writer opened.
	Elapsed         time.Duration // Elapsed pack transfer/index time when available.
}

type CloneResult struct {
	// Attempts records ordered repository access candidates without credentials.
	Attempts     []ProbeAttempt
	Incomplete   bool
	SkippedPaths []string
	Repository   Repository
	Commit       string
	ResolvedRef  string
	Engine       string
	Path         string
	SizeBytes    int64
}

// Diagnostic contains safe, actionable information about a Git operation.
type Diagnostic struct {
	Code           string
	Phase          string
	Message        string
	Recommendation string
	Host           string
	Ref            string
	Transport      string
	// HTTPStatusCode is the response status when an HTTP request reached a server.
	HTTPStatusCode int
	Duration       time.Duration
	Timeout        time.Duration
	Retryable      bool
}

// EventKind identifies the type of structured Git operation event.
type EventKind string

const (
	EventProgress   EventKind = "progress"
	EventDiagnostic EventKind = "diagnostic"
)

// OperationEvent reports progress and diagnostics.
type OperationEvent struct {
	Kind            EventKind
	Operation       string
	Engine          string
	Phase           string
	At              time.Time
	Percent         int
	ReceivedObjects int64
	TotalObjects    int64
	BytesReceived   int64
	BytesPerSecond  int64         // Average pack payload rate since its writer opened.
	Elapsed         time.Duration // Elapsed pack transfer/index time when available.
	Diagnostic      *Diagnostic
}

// CredentialTestRequest asks GitOps to verify a host credential.
type CredentialTestRequest struct {
	Host       string
	Credential *Credential
	Timeout    time.Duration
	OnEvent    func(OperationEvent)
}

// CredentialStatus records what the credential check established about the credential.
type CredentialStatus string

const (
	// CredentialStatusUnknown means the check could not establish whether the credential was accepted.
	CredentialStatusUnknown CredentialStatus = "unknown"
	// CredentialStatusAccepted means the checked endpoint accepted the credential.
	CredentialStatusAccepted CredentialStatus = "accepted"
	// CredentialStatusRejected means the checked endpoint rejected the credential.
	CredentialStatusRejected CredentialStatus = "rejected"
)

// ProfileAccessStatus records whether the provider's user-profile endpoint was readable.
type ProfileAccessStatus string

const (
	// ProfileAccessNotChecked means no user-profile request was made.
	ProfileAccessNotChecked ProfileAccessStatus = "not_checked"
	// ProfileAccessAllowed means the provider allowed access to the user profile.
	ProfileAccessAllowed ProfileAccessStatus = "allowed"
	// ProfileAccessDenied means the provider denied access to the user profile.
	ProfileAccessDenied ProfileAccessStatus = "denied"
	// ProfileAccessInsufficientScope means the credential was accepted but lacks a scope for profile access.
	ProfileAccessInsufficientScope ProfileAccessStatus = "insufficient_scope"
)

// CredentialTestResult separates credential acceptance from user-profile access.
type CredentialTestResult struct {
	CredentialStatus CredentialStatus
	ProfileAccess    ProfileAccessStatus
	APIURL           string
	CheckedAt        time.Time
	Diagnostic       Diagnostic
}

// CredentialTestError reports an unsuccessful credential check with a safe diagnostic.
type CredentialTestError struct {
	Diagnostic Diagnostic
	cause      error
}

func (credentialTestError *CredentialTestError) Error() string {
	if credentialTestError == nil {
		return "credential test failed"
	}
	if credentialTestError.Diagnostic.Message != "" {
		return credentialTestError.Diagnostic.Message
	}
	return "credential test failed"
}

func (credentialTestError *CredentialTestError) Unwrap() error {
	if credentialTestError == nil {
		return nil
	}
	return credentialTestError.cause
}

type CheckoutRequest struct {
	Path    string
	Ref     string
	Commit  string
	Timeout time.Duration
	OnEvent func(OperationEvent)
}

type CheckoutResult struct {
	Path   string
	Commit string
	Engine string
}

type engine interface {
	Name() string
	Probe(context.Context, Repository, ProbeRequest, Credential, time.Duration, sharedproxy.Policy) (ProbeResult, error)
	Clone(context.Context, Repository, CloneRequest, Credential, time.Duration, sharedproxy.Policy) (CloneResult, error)
}
