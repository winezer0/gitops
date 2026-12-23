package gitops

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	gittransport "github.com/go-git/go-git/v5/plumbing/transport"
)

const (
	DiagnosticCredentialAttempt  = "git_credential_attempt"
	DiagnosticCredentialFailure  = "git_credential_attempt_failed"
	DiagnosticCredentialSuccess  = "git_credentials_succeeded"
	CredentialPhase              = "credential_selection"
	repositoryUnavailableMessage = "Repository does not exist or the selected credential has no read permission."
	credentialRejectedMessage    = "The selected credential was rejected or has no repository read permission."
)

type credentialExecution struct {
	Client  *Client
	URL     string
	Timeout time.Duration
	OnEvent func(OperationEvent)
}

// executeCredentialPlan shares one timeout and one ordered plan across probes and
// clones. A failed configured identity never falls through to a local identity.
func executeCredentialPlan[T any](ctx context.Context, execution credentialExecution, run func(context.Context, *Client, CredentialAttempt) (T, error)) (T, []ProbeAttempt, error) {
	var value T
	ctx, cancel := context.WithTimeout(ctx, execution.Timeout)
	defer cancel()
	plan, err := execution.Client.PlanCredentials(execution.URL)
	if err != nil {
		diagnostic := diagnosticForError(err, CredentialPhase, Repository{}, "", execution.Timeout, 0)
		return value, nil, &OperationError{Kind: errorKind(err), Cause: err, Diagnostic: &diagnostic}
	}

	var attempts []ProbeAttempt
	var failures []error
	var summaries []string
	for _, candidate := range plan {
		if ctx.Err() != nil {
			return value, attempts, ctx.Err()
		}
		client := *execution.Client
		client.credentialOwner = execution.Client
		client.config.CredentialsByHost = nil
		client.config.DefaultCredentials = nil
		client.config.DiscoverTransports = false
		if candidate.Credential != nil || execution.Client.config.DiscoverTransports {
			if candidate.Credential != nil {
				client.config.DiscoverSSHKeys = false
			}
			client.config.FallbackGitTransportOnAuthFailure = false
			client.config.ProbeTransportsFor = nil
		}

		emitAuthDiagnostic(execution.OnEvent, DiagnosticCredentialAttempt, fmt.Sprintf("Trying %s using %s.", candidate.Transport, candidate.Source))
		value, err = run(ctx, &client, candidate)
		if candidate.Credential == nil && !execution.Client.config.DiscoverTransports {
			return value, attempts, err
		}
		diagnostic := attemptDiagnostic(err)
		attempts = append(attempts, ProbeAttempt{CredentialSource: candidate.Source, URL: candidate.URL, Transport: string(candidate.Transport), Succeeded: err == nil, Diagnostic: diagnostic})
		if err == nil {
			emitAuthDiagnostic(execution.OnEvent, DiagnosticCredentialSuccess, fmt.Sprintf("Repository access succeeded over %s using %s.", candidate.Transport, candidate.Source))
			return value, attempts, nil
		}
		failures = append(failures, err)
		summary := fmt.Sprintf("%d. %s (%s): %s", len(attempts), candidate.Source, candidate.Transport, diagnostic.Message)
		summaries = append(summaries, summary)
		emitAuthDiagnostic(execution.OnEvent, DiagnosticCredentialFailure, summary)
		if !canTryNextCandidate(err, candidate) || ctx.Err() != nil {
			break
		}
	}
	diagnostic := *attemptDiagnostic(err)
	diagnostic.Message += fmt.Sprintf("\nGit repository access failed after %d credential attempt(s).\n%s", len(attempts), strings.Join(summaries, "\n"))
	kind := ErrorKind(ErrorCode(err))
	if ctx.Err() != nil {
		kind = ErrorKind(ErrorCode(ctx.Err()))
		failures = append(failures, ctx.Err())
	}
	return value, attempts, &OperationError{Kind: kind, Retryable: diagnostic.Retryable, Cause: errors.Join(failures...), Diagnostic: &diagnostic}
}

func terminalCandidateError(err error) bool {
	for _, terminal := range []error{context.Canceled, context.DeadlineExceeded, fs.ErrNotExist, ErrInvalidReference, ErrNoReferences, ErrHostNotAllowed, ErrSSHHostKeyChanged, ErrSSHHostKeyNotTrusted, ErrSSHHostKeyTrustNotConfigured, ErrSSHHostKeyStoreFailed, ErrProxy} {
		if errors.Is(err, terminal) {
			return true
		}
	}
	return false
}

func canTryNextCredential(err error) bool {
	if terminalCandidateError(err) {
		return false
	}
	switch ErrorKind(ErrorCode(err)) {
	case ErrorAuthentication, ErrorCredentialMissing, ErrorNotFound:
		return true
	default:
		return false
	}
}

func attemptDiagnostic(err error) *Diagnostic {
	if err == nil {
		return nil
	}
	diagnostic := &Diagnostic{Code: DiagnosticCredentialFailure, Phase: CredentialPhase}
	var operation *OperationError
	structuredMessage := false
	if errors.As(err, &operation) && operation.Diagnostic != nil {
		*diagnostic = *operation.Diagnostic
		// Structured diagnostics already own redaction and actionable details.
		structuredMessage = diagnostic.Message != ""
	}
	if ErrorCode(err) == string(ErrorNotFound) && canTryNextCredential(err) {
		diagnostic.Message = repositoryUnavailableMessage
	}
	if ErrorCode(err) == string(ErrorAuthentication) && canTryNextCredential(err) {
		diagnostic.Message = credentialRejectedMessage
	}
	if diagnostic.HTTPStatusCode == 0 {
		switch {
		case errors.Is(err, gittransport.ErrAuthorizationFailed):
			diagnostic.HTTPStatusCode = http.StatusForbidden
		case errors.Is(err, gittransport.ErrAuthenticationRequired):
			diagnostic.HTTPStatusCode = http.StatusUnauthorized
		case errors.Is(err, gittransport.ErrRepositoryNotFound):
			diagnostic.HTTPStatusCode = http.StatusNotFound
		}
	}
	if diagnostic.HTTPStatusCode != 0 && !strings.Contains(diagnostic.Message, fmt.Sprintf("HTTP %d", diagnostic.HTTPStatusCode)) {
		diagnostic.Message += fmt.Sprintf(" HTTP %d.", diagnostic.HTTPStatusCode)
	}
	if detail := safeErrorDetails(err); !structuredMessage && detail != "" && !strings.Contains(diagnostic.Message, detail) {
		diagnostic.Message += errorDetailPrefix + detail
	}

	return diagnostic
}

func emitAuthDiagnostic(observer func(OperationEvent), code, message string) {
	emitProgress(observer, OperationEvent{Kind: EventDiagnostic, Phase: CredentialPhase, At: time.Now().UTC(), Diagnostic: &Diagnostic{Code: code, Phase: CredentialPhase, Message: message}})
}

func (client *Client) hasCredentialScopes() bool {
	return client.config.CredentialsByHost != nil || client.config.DefaultCredentials != nil
}

func (client *Client) probeConfigured(ctx context.Context, request ProbeRequest) (ProbeResult, error) {
	result, attempts, err := executeCredentialPlan(ctx, credentialExecution{Client: client, URL: request.URL, Timeout: client.requestTimeout(request.Timeout), OnEvent: request.OnEvent}, func(ctx context.Context, inner *Client, candidate CredentialAttempt) (ProbeResult, error) {
		next := request
		next.URL, next.Credential = candidate.URL, candidate.Credential
		return inner.Probe(ctx, next)
	})
	if len(attempts) > 0 {
		result.Attempts = attempts
	}
	var operation *OperationError
	if errors.As(err, &operation) && operation.Diagnostic != nil {
		result.Diagnostic = operation.Diagnostic
	}
	return result, err
}

func (client *Client) cloneConfigured(ctx context.Context, request CloneRequest) (CloneResult, error) {
	result, attempts, err := executeCredentialPlan(ctx, credentialExecution{Client: client, URL: request.URL, Timeout: client.requestTimeout(request.Timeout), OnEvent: request.OnEvent}, func(ctx context.Context, inner *Client, candidate CredentialAttempt) (CloneResult, error) {
		next := request
		next.URL, next.Credential = candidate.URL, candidate.Credential
		return inner.Clone(ctx, next)
	})
	result.Attempts = attempts
	return result, err
}

func canTryNextCandidate(err error, candidate CredentialAttempt) bool {
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verification *tls.CertificateVerificationError
	if terminalCandidateError(err) {
		return false
	}
	if errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid) || errors.As(err, &verification) {
		return false
	}
	if canTryNextCredential(err) {
		return true
	}
	// Network failures may be protocol-specific, but never bypass terminal trust errors.
	return candidate.Credential == nil && ErrorKind(ErrorCode(err)) == ErrorNetwork && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}
