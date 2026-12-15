package gitops

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"time"
)

const defaultDiscoveryTimeout = 15 * time.Second

func (client *Client) discoveryTimeout() time.Duration {
	if client.config.ProbeTimeout > 0 {
		return client.config.ProbeTimeout
	}
	return defaultDiscoveryTimeout
}

type candidateProbeResult struct {
	index  int
	result ProbeResult
	err    error
}

// probeConcurrent returns the first validated repository read. Canceled workers
// release their resources independently and cannot emit events after return.
func (client *Client) probeConcurrent(parent context.Context, request ProbeRequest) (ProbeResult, error) {
	started := time.Now()
	if request.Timeout < 0 {
		return ProbeResult{}, operationError(ErrInvalidURL)
	}
	timeout := client.requestTimeout(request.Timeout)
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	base, _, err := client.prepare(ctx, request.URL, request.Credential)
	if err != nil {
		return client.probeFailure(ProbeResult{}, err, "host_validation", base, request.Ref, timeout, started, request.OnEvent)
	}
	transports, err := client.config.ProbeTransportsFor(base)
	if err != nil {
		return ProbeResult{}, operationError(err)
	}
	candidates, err := discoveryCandidates(base, transports)
	if err != nil {
		return ProbeResult{}, operationError(err)
	}
	workerContext, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	results := make(chan candidateProbeResult, len(candidates))
	var eventMu sync.Mutex
	eventsOpen := true
	defer func() { eventMu.Lock(); eventsOpen = false; eventMu.Unlock() }()
	one := *client
	one.config.ProbeTransportsFor = nil
	one.config.FallbackGitTransportOnAuthFailure = false
	for index, candidate := range candidates {
		go func(index int, candidate Repository) {
			release, acquireErr := discoveryConnections.acquire(workerContext, candidate.Host)
			if acquireErr != nil {
				results <- candidateProbeResult{index: index, err: acquireErr}
				return
			}
			defer release()
			input := request
			input.URL = candidate.URL
			input.Timeout = timeout
			input.Credential = discoveryCredential(request.Credential, candidate.Transport)
			input.OnEvent = func(event OperationEvent) {
				// Candidate failures belong to Attempts, not the final operation status.
				if event.Diagnostic != nil && event.Diagnostic.Code != "git_ssh_host_key_first_trusted" {
					return
				}
				eventMu.Lock()
				defer eventMu.Unlock()
				if eventsOpen {
					emitProgress(request.OnEvent, event)
				}
			}
			result, err := one.Probe(workerContext, input)
			results <- candidateProbeResult{index: index, result: result, err: err}
		}(index, candidate)
	}
	attempts := make([]ProbeAttempt, len(candidates))
	finished := make([]bool, len(candidates))
	finish := func(result ProbeResult, err error) (ProbeResult, error) {
		stopWorkers()
		eventMu.Lock()
		eventsOpen = false
		eventMu.Unlock()
		for index, candidate := range candidates {
			if !finished[index] {
				cause := error(context.Canceled)
				if ctx.Err() != nil {
					cause = ctx.Err()
				}
				diagnostic := diagnosticForError(cause, "reference_lookup", candidate, request.Ref, timeout, time.Since(started))
				if err == nil {
					diagnostic.Code = "git_protocol_probe_superseded"
					diagnostic.Message = "Canceled because another protocol successfully resolved the requested reference."
					diagnostic.Recommendation = "Use the successful repository URL."
				}
				attempts[index] = ProbeAttempt{URL: candidate.URL, Transport: candidate.Transport, Diagnostic: &diagnostic}
			}
		}
		result.Attempts = attempts
		emitProgress(request.OnEvent, OperationEvent{Kind: EventDiagnostic, Operation: "probe", Engine: result.Engine, Diagnostic: result.Diagnostic})
		return result, err
	}
	var failure ProbeResult
	var failureErr error
	for range candidates {
		var completed candidateProbeResult
		select {
		case completed = <-results:
		case <-ctx.Done():
			failure, failureErr = client.probeFailure(failure, ctx.Err(), "reference_lookup", base, request.Ref, timeout, started, nil)
			return finish(failure, failureErr)
		}
		finished[completed.index] = true
		candidate := candidates[completed.index]
		diagnostic := completed.result.Diagnostic
		if diagnostic == nil && completed.err != nil {
			value := diagnosticForError(completed.err, "reference_lookup", candidate, request.Ref, timeout, time.Since(started))
			diagnostic = &value
		}
		attempts[completed.index] = ProbeAttempt{URL: candidate.URL, Transport: candidate.Transport, Succeeded: completed.err == nil, Diagnostic: diagnostic}
		if completed.err == nil && ctx.Err() == nil {
			return finish(completed.result, nil)
		}
		if completed.err != nil && (failureErr == nil || errors.Is(completed.err, ErrInvalidReference)) {
			failure, failureErr = completed.result, completed.err
		}
	}
	if ctx.Err() != nil {
		failure, failureErr = client.probeFailure(failure, ctx.Err(), "reference_lookup", base, request.Ref, timeout, started, nil)
	}
	return finish(failure, failureErr)
}

func discoveryCandidates(base Repository, transports []string) ([]Repository, error) {
	if len(transports) == 0 || len(transports) > 3 {
		return nil, ErrUnsupportedTransport
	}
	seen := make(map[string]bool)
	original, err := url.Parse(base.URL)
	if err != nil {
		return nil, ErrInvalidURL
	}
	var candidates []Repository
	for _, transport := range transports {
		if seen[transport] || (transport != TransportHTTP && transport != TransportHTTPS && transport != TransportSSH) {
			return nil, ErrUnsupportedTransport
		}
		seen[transport] = true
		value := *original
		value.Scheme, value.User = transport, nil
		if transport == TransportSSH {
			value.User = url.User("git")
		}
		candidate, err := ParseURL(value.String())
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

func discoveryCredential(credential *Credential, transport string) *Credential {
	if credential == nil {
		return nil
	}
	if (transport == TransportHTTP && credential.HTTPTransport != TransportHTTP) || (transport == TransportHTTPS && credential.HTTPTransport == TransportHTTP) {
		return nil
	}
	copy := *credential
	if transport == TransportSSH {
		copy.Token, copy.Password = "", ""
	} else {
		copy.SSHPrivateKey, copy.SSHPrivateKeyPath, copy.Passphrase = nil, "", ""
		copy.HTTPTransport = transport
	}
	if !credentialHasSecret(copy) {
		return nil
	}
	return &copy
}
