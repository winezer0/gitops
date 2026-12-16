package gitops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"runtime"
	"syscall"
	"time"
	"unicode/utf8"

	gitTransport "github.com/go-git/go-git/v5/plumbing/transport"
	gitHTTP "github.com/go-git/go-git/v5/plumbing/transport/http"
)

func windowsCheckoutPathError(err error) bool {
	var pathError *fs.PathError
	return runtime.GOOS == "windows" && errors.As(err, &pathError) && errors.Is(pathError.Err, syscall.Errno(123))
}

func successDiagnostic(repository Repository, ref string, timeout, duration time.Duration) Diagnostic {
	return Diagnostic{
		Code: "git_probe_succeeded", Phase: "reference_lookup", Message: "Git remote references were read successfully.",
		Host: limitedDiagnosticText(repository.Host, 255), Ref: limitedDiagnosticText(ref, 256), Transport: repository.Transport, Duration: duration, Timeout: timeout,
	}
}

func diagnosticForError(err error, phase string, repository Repository, ref string, timeout, duration time.Duration) Diagnostic {
	var cleanup *workspaceCleanupFailure
	if errors.As(err, &cleanup) {
		diagnostic := diagnosticForError(cleanup.primary, phase, repository, ref, timeout, duration)
		diagnostic.Message = limitedDiagnosticText(diagnostic.Message+messageCleanupWarning+safeErrorDetails(cleanup.cleanup), 4096)
		return diagnostic
	}
	var operation *OperationError
	if errors.As(err, &operation) && operation.Diagnostic != nil {
		diagnostic := *operation.Diagnostic
		isFallbackDiagnostic := diagnostic.Code == "git_transport_fallback_failed"
		if !isFallbackDiagnostic && diagnostic.Phase == "" {
			diagnostic.Phase = phase
			diagnostic.Transport = repository.Transport
		}
		diagnostic.Host = limitedDiagnosticText(repository.Host, 255)
		diagnostic.Ref = limitedDiagnosticText(ref, 256)
		diagnostic.Timeout = timeout
		diagnostic.Duration = duration
		return diagnostic
	}

	kind, retryable := classifyError(err)
	diagnostic := Diagnostic{
		Code: "git_remote_failed", Phase: phase, Message: "Git could not complete the requested operation.",
		Recommendation: "Check the repository URL, host policy, credentials, and network connectivity.",
		Host:           limitedDiagnosticText(repository.Host, 255), Ref: limitedDiagnosticText(ref, 256), Transport: repository.Transport, Duration: duration, Timeout: timeout, Retryable: retryable,
	}
	switch {
	case windowsCheckoutPathError(err):
		diagnostic.Code = "git_checkout_path_unsupported"
		diagnostic.Phase = "checkout"
		diagnostic.Message = "A repository path cannot be materialized on this Windows filesystem."
		diagnostic.Recommendation = "Clone and scan on Linux, or rename repository files that use Windows-reserved names or characters."
		diagnostic.Retryable = false
	case errors.Is(err, ErrInvalidURL):
		diagnostic.Code, diagnostic.Phase = "invalid_repository_url", "url_validation"
		diagnostic.Message = "Repository URL is invalid or uses an unsupported transport."
		diagnostic.Recommendation = "Use an HTTP, HTTPS, or SSH Git URL without embedded credentials, query parameters, or fragments."
	case errors.Is(err, ErrUnsupportedTransport):
		diagnostic.Code, diagnostic.Phase = "unsupported_git_transport", "url_validation"
		diagnostic.Message = "Repository URL uses an unsupported Git transport."
		diagnostic.Recommendation = "Use HTTP, HTTPS, or SSH transport."
	case errors.Is(err, ErrProxy):
		diagnostic.Code, diagnostic.Phase = "git_proxy_failed", "proxy_connect"
		diagnostic.Message = "The configured outbound proxy could not be loaded or initialized."
		diagnostic.Recommendation = "Check the Git proxy settings and retry the operation."
		diagnostic.Retryable = true
	case errors.Is(err, ErrHostNotAllowed):
		diagnostic.Code, diagnostic.Phase = "source_host_not_allowed", "host_policy"
		diagnostic.Message = "Repository host is not allowed."
		diagnostic.Recommendation = "Add this host to the Git host allowlist and configure credentials for it if required."
	case errors.Is(err, ErrCredentialNotConfigured):
		diagnostic.Code, diagnostic.Phase = "git_host_credential_not_configured", "credential_lookup"
		diagnostic.Message = "No host-specific Git credential is configured."
		diagnostic.Recommendation = "Save a credential for this exact Git host before testing it."
	case errors.Is(err, ErrNoReferences):
		diagnostic.Code, diagnostic.Phase = "repository_not_found", "reference_lookup"
		diagnostic.Message = "Repository did not advertise any readable references."
		diagnostic.Recommendation = "Confirm the repository path and that the account can read at least one branch or tag."
	case errors.Is(err, ErrInvalidReference):
		diagnostic.Code, diagnostic.Phase = "ref_not_found", "ref_validation"
		diagnostic.Message = "Requested branch, tag, or commit was not found."
		diagnostic.Recommendation = "Check the ref spelling and confirm that the remote advertises the requested branch or tag."
	case errors.Is(err, context.Canceled):
		diagnostic.Code = "git_operation_canceled"
		diagnostic.Message = "Git operation was canceled."
		diagnostic.Recommendation = "Retry the operation if it was canceled unintentionally."
	case errors.Is(err, context.DeadlineExceeded):
		diagnostic.Code = "git_probe_timeout"
		diagnostic.Message = fmt.Sprintf(messageOperationTimeout, phase, timeout.Round(time.Millisecond))
		diagnostic.Recommendation = "Review the failed phase and operation time limit; check connectivity for transfer failures and increase the limit for large repositories."
		diagnostic.Retryable = true
	case errors.Is(err, ErrSSHHostKeyChanged):
		diagnostic.Code, diagnostic.Phase = "git_ssh_host_key_changed", "host_key_validation"
		diagnostic.Message = "The SSH host key differs from the trusted key."
		diagnostic.Recommendation = "Confirm the server key change before removing the old known_hosts entry."
	case errors.Is(err, ErrSSHHostKeyNotTrusted):
		diagnostic.Code, diagnostic.Phase = "git_ssh_host_key_unknown", "host_key_validation"
		diagnostic.Message = "The SSH host key is not trusted."
		diagnostic.Recommendation = "Enable SSH trust on first use or add this host to known_hosts."
	case errors.Is(err, ErrSSHHostKeyStoreFailed):
		diagnostic.Code, diagnostic.Phase = "git_ssh_host_key_store_failed", "host_key_validation"
		diagnostic.Message = "The SSH host key could not be saved."
		diagnostic.Recommendation = "Check that the configured trust directory is writable and has available space."
	case filesystemError(err):
		diagnostic.Code = filesystemFailureCode
		diagnostic.Message = filesystemFailureMessage
		diagnostic.Recommendation = filesystemFailureRecommendation
		diagnostic.Retryable = false
	case kind == ErrorAuthentication:
		diagnostic.Code, diagnostic.Phase = "credential_rejected", "authentication"
		diagnostic.Message = "Repository credentials were rejected or do not grant read access."
		diagnostic.Recommendation = "Check that the credential is current, has repository read permission, and is mapped to the exact Git host."
	case kind == ErrorNotFound:
		diagnostic.Code = "repository_not_found"
		diagnostic.Message = "Repository was not found or is not readable."
		diagnostic.Recommendation = "Check the repository path and confirm that the configured credential has read access."
	case kind == ErrorNetwork:
		diagnostic.Code = "git_host_unreachable"
		diagnostic.Message = "The repository host could not be reached."
		diagnostic.Recommendation = "Check network routes, firewall rules, VPN access, DNS, and proxy configuration."
		diagnostic.Retryable = true
	case kind == ErrorUnsupported:
		diagnostic.Code = "git_operation_unsupported"
		diagnostic.Message = "GitOps does not support the requested operation or configuration."
		diagnostic.Recommendation = "Use a supported transport and operation."
	case kind == ErrorResourceLimit:
		diagnostic.Code = "git_resource_limit"
		diagnostic.Message = "The Git operation exceeded a configured resource limit."
		diagnostic.Recommendation = "Reduce the checkout size or increase the configured resource limit."
	}
	if details := safeErrorDetails(err); details != "" {
		diagnostic.Message += errorDetailPrefix + details
	}
	return diagnostic
}

func filesystemError(err error) bool {
	var path *os.PathError
	var link *os.LinkError
	return errors.As(err, &path) || errors.As(err, &link)
}

func limitedDiagnosticText(value string, maximum int) string {
	if len(value) <= maximum {
		return value
	}
	for maximum > 0 && !utf8.RuneStart(value[maximum]) {
		maximum--
	}
	return value[:maximum]
}

func httpStatusCodeFromError(err error) int {
	switch {
	case errors.Is(err, gitTransport.ErrAuthenticationRequired):
		return http.StatusUnauthorized
	case errors.Is(err, gitTransport.ErrAuthorizationFailed):
		return http.StatusForbidden
	case errors.Is(err, gitTransport.ErrRepositoryNotFound):
		return http.StatusNotFound
	}
	var responseError *gitHTTP.Err
	if errors.As(err, &responseError) {
		return responseError.StatusCode()
	}
	return 0
}

func errorKind(err error) ErrorKind {
	var cleanup *workspaceCleanupFailure
	if errors.As(err, &cleanup) {
		return errorKind(cleanup.primary)
	}
	var operation *OperationError
	if errors.As(err, &operation) {
		return operation.Kind
	}
	kind, _ := classifyError(err)
	return kind
}
