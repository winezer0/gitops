# GitOps

## Ordered protocol discovery

Set `Config.DiscoverTransports: true` to make `Probe` and `Clone` execute the same ordered access plan, including explicit HTTPS and SSH URLs. Configured host credentials precede defaults; within each scope the input protocol comes first. With `StrictCredentialScopes`, a host identity shadows the default for the same protocol. Configured failures never fall through to local identities.

When no scoped identity applies, the input protocol is tried first, followed by HTTPS/SSH (or the protocols supplied by `ProbeTransportsFor`). Explicit HTTP stays HTTP. Cross-protocol custom ports are not guessed. Success stops the plan; all candidates share the request timeout. Authentication/repository-access errors permit another candidate; network errors permit another unconfigured candidate. Proxy configuration, certificate validation, SSH trust, ref, filesystem, cancellation and total-timeout errors stop execution. Nested implicit transport fallback is disabled inside this plan.

Both result types expose `Attempts`; failures retain safe summaries and original causes. Clone candidates retain ref/commit and limits, and reuse the existing isolated staging/cleanup lifecycle. Leave `DiscoverTransports` unset to retain the earlier concurrent shorthand discovery behavior.


[简体中文](README.md)

GitOps is a Go package for controlled probing, cloning, and validation of HTTP, HTTPS, and SSH Git repositories inside applications. It provides remote reference resolution, bounded cloning, worktree validation, and credential checks; callers provide credential storage and host/DNS security policies.

## Features

Set `Config.ProbeTransportsFor` to enable concurrent discovery for scheme-less addresses. The callback returns permitted transports (HTTP requires explicit inclusion), and `CredentialForRepository` resolves each candidate's independent credential. The first candidate that resolves the requested reference returns immediately and cancels the others without waiting for timeout or cleanup. Candidates share one deadline and connection limits of 32 globally and 4 per host. `ProbeResult.Attempts` reports candidate states and `Repository.URL` identifies the successful address. Clone uses the same discovery and selected address; `Config.ProbeTimeout` bounds pre-clone discovery (15 seconds by default). Without this callback, the defaults below apply.

For a repository address without a scheme, `ParseURL` assumes HTTPS. `Client.Probe` and `Client.Clone` use `Credential.HTTPTransport` (`http` or `https`) for that address; an explicit URL scheme always wins. The same preference selects the default provider API scheme. An eligible SSH fallback always uses HTTPS. An explicit `Credential.APIURL` keeps its own scheme. Empty `HTTPTransport` retains the HTTPS default.

When HTTP(S) reference lookup fails for a path without `.git`, GitOps checks the `.git` candidate once. A successful probe returns the effective URL in `ProbeResult.Repository.URL`; clone uses that candidate as its remote. Authentication, host validation, and timeout failures do not trigger this retry.

SSH URLs and SCP-style addresses also retry once with `.git` when the remote explicitly reports that the repository is unavailable. This applies to direct access, protocol discovery, and protocol fallback. The original username, host, port, and path form are preserved. SSH authentication, host-key, network, timeout, and local filesystem failures do not trigger suffix retries.

GitOps provides the following operations:

- `ParseURL`: parses and validates repository URLs.
- `Client.Probe`: probes a repository and resolves branches, tags, and commit references.
- `Client.Clone`: clones a repository with configurable ref, shallow depth, sparse paths, and recursive submodules.
- `Client.Checkout`: checks out a branch, tag, or commit.
- `Client.ValidateCheckout`: validates a local worktree's remote URL, commit, and clean status.
- `Client.Probe`: checks whether credentials can read a specified repository.
- `Client.TestHostCredential`: supports GitHub, GitLab, Gitea, and configured custom HTTPS user APIs; verifies SSH keys with a host-key-verified handshake.

`Probe` checks whether credentials can access a specified repository. `TestHostCredential` does not require a repository path: token credentials are checked through the selected provider's user API (HTTPS by default; `HTTPTransport` or an explicit `APIURL` may select HTTP), while SSH credentials are checked with a Go SSH handshake that enforces strict host-key verification. Results expose separate `CredentialStatus` and `ProfileAccess` fields. Failed host checks return the result together with `*CredentialTestError`; inspect `Diagnostic.Code` for the specific reason. A successful provider API check does not prove access to a particular private repository. Use `Probe` to check repository access.

Callers should inspect both the result and the error. For example, a profile API scope denial can have `CredentialStatus` set to `accepted` while `ProfileAccess` is `insufficient_scope`:

```go
result, err := client.TestHostCredential(ctx, request)
if err != nil {
	var testErr *gitops.CredentialTestError
	if errors.As(err, &testErr) {
		log.Printf("credential=%s profile_access=%s code=%s",
			result.CredentialStatus, result.ProfileAccess, testErr.Diagnostic.Code)
	}
	return err
}
log.Printf("credential=%s profile_access=%s", result.CredentialStatus, result.ProfileAccess)
```

The caller supplies `ctx`, `client`, and `request`; import `errors`, `log`, and `github.com/winezer0/gitops`.

Provider API requests do not follow redirects, preventing tokens from being forwarded to redirect targets. Custom API endpoints must use HTTPS and must not include user information, query parameters, or fragments.

## Quick start

The snippet assumes it is inside a caller function that returns `error`; the application provides `ctx`, `repositoryURL`, `credentials`, and `ssrfPolicy`. It uses a repository-scoped credential callback and assumes imports for `fmt` and `github.com/winezer0/gitops`.

```go
client, err := gitops.NewClient(gitops.Config{
    AllowedHosts: []string{"github.com", "git.example.org"},
    Timeout:      2 * time.Minute,
    CredentialForRepository: func(repository gitops.Repository) (gitops.Credential, error) {
        return credentials.ForRepository(repository.Host, repository.Path)
    },
    ValidateHost: ssrfPolicy.ValidateGitHost,
})
if err != nil {
    return err
}

result, err := client.Probe(ctx, gitops.ProbeRequest{
    URL: repositoryURL, Ref: "main",
})
if err != nil {
    return err
}
fmt.Printf("resolved commit: %s\n", result.ResolvedCommit)
```

## Credentials and security

`Probe` and `Clone` resolve credentials in this order:

1. A request's explicit `Credential` overrides configuration and local SSH discovery.
2. `Config.CredentialsByHost` precedes `Config.DefaultCredentials`; an exact host:port entry precedes a bare-host entry. Each scope tries the URL protocol first, then configured HTTPS and SSH identities. Scheme-less addresses may also use explicitly configured HTTP credentials. Identical credentials are deduplicated within the same protocol. Set `StrictCredentialScopes: true` to select only the nearest configured scope per protocol: failure never retries a broader scope on that protocol. The default retains ordered scope retries. Neither mode falls back to local discovery after configured identities fail.
3. Only when no applicable host/default identity exists does GitOps use `CredentialForRepository`, then opt-in local SSH discovery (`DiscoverSSHKeys`) or anonymous access. Configured identities prevent reading local SSH configuration and keys. Failed configured identities never fall through to local SSH.

Configured attempts share one deadline. Authentication, missing-credential, and remote repository-not-found failures may try the next configured identity. Network, TLS, local filesystem, reference, cancellation, timeout, and host-key failures stop the plan. Protocol conversion preserves the repository path; custom ports require an explicit matching protocol URL. Explicit HTTPS/SSH URLs never downgrade to HTTP.

```go
client, err := gitops.NewClient(gitops.Config{
    CredentialsByHost: map[string]gitops.ProtocolCredentials{
        "git.example.com": {
            gitops.TransportHTTPS: {Username: "reader", Token: token},
            gitops.TransportSSH:   {SSHPrivateKeyPath: configuredKeyPath},
        },
    },
    DefaultCredentials: gitops.ProtocolCredentials{
        gitops.TransportSSH: {SSHPrivateKeyPath: defaultKeyPath},
    },
    DiscoverSSHKeys: true, // Used only when no configured identity applies.
})
```

`PlanCredentials` exposes ordered URLs, protocols, sources, and credentials without reading local SSH files; treat its return value as secret data. `OnEvent` reports credential attempts, failures, and success. `ProbeResult.Attempts` includes attempted configured routes. Recursive submodules resolve their own host identities under the workspace deadline. TanSpec supplies configuration and consumes results; credential selection belongs to GitOps.

Host credential tests receive an explicit `CredentialTestRequest.Credential`. Repository callbacks should return credentials only for the requested repository scope. HTTP and HTTPS repositories use a username and token/password. SSH credentials can use private-key bytes or a private-key path, with an optional passphrase.

The Go engine verifies HTTPS certificates by default and requires an explicit SSH host-key trust source, such as configured `known_hosts` files or an application callback. Local SSH config and key discovery are opt-in through `DiscoverSSHKeys`. Do not put keys or tokens in repository URLs.

Applications can set `SSHTrustOnFirstUseFile` to a persistent `known_hosts` path to record a host key on first contact. Later connections reload this file and reject changed keys; the connection also fails if the key cannot be saved. With this option unset, strict verification remains in effect. Keep the directory persistent and restrict write access to the service account.

To retry an alternate Git transport after authentication failure, enable `FallbackGitTransportOnAuthFailure`. GitOps tries the original URL first; eligible HTTP(S) failures can fall back to SSH, and eligible SSH failures can fall back to HTTPS. The original HTTP(S) port is not reused for SSH. Network, TLS, missing-repository, and invalid-reference failures do not trigger fallback; HTTPS never downgrades automatically to HTTP. HTTP URLs must explicitly use `http://`. HTTP transmits repository contents and configured credentials without encryption, so use it only for repositories on trusted networks.

Scoped host/default credentials use the ordered plan above instead of legacy protocol fallback. Legacy HTTP(S) authentication failures cannot replace a configured HTTP identity with local SSH.

A hostname-only entry in `AllowedHosts` permits custom ports on that host. An entry that includes a port restricts access to that port. Server applications should configure both `AllowedHosts` and `ValidateHost` to apply DNS and SSRF policies before repository, provider API, and submodule requests.

System credential helpers are not supported. Integrations should load credentials through a request or `CredentialForRepository`.

## Clone behavior

Network probes, clones, credential checks, and ref checkouts use the caller's `context.Context` and obey request or client timeouts. `ValidateCheckout` is a synchronous local check and does not accept a context. Clone defaults to depth 1 and a 5 GiB workspace size limit (`MaxCloneBytes`). The destination must not already exist unless `ReplaceExisting` is set. `ReusePinned` reuses a matching clean checkout only when a fixed commit was requested. `DestinationRoot` can restrict clone paths. Results identify the engine used.

`SparsePaths` contains repository-root-relative directories, for example `[]string{"cmd", "internal/source"}`. The Go engine materializes only the selected directories in the worktree; the current go-git transport may still download repository objects for other paths. An empty list checks out the full repository.

Submodule recursion is disabled by default. When `CloneRequest.RecurseSubmodules` is set, GitOps clones each submodule at the gitlink commit recorded by its parent; submodule branches are not advanced. The root clone depth is passed to every submodule. Relative URLs are resolved against the parent repository URL, and every resolved submodule URL receives the same host, SSRF, and credential checks as the root. The timeout and clone size limit cover the entire workspace. Recursion beyond 32 levels returns a resource-limit error. `Probe` checks only the root repository and requested ref; submodule access is checked during recursive cloning.

Pinned commits are fetched within the requested shallow depth. If the commit is not available at that depth, cloning returns `ErrCommitUnavailableAtDepth` instead of silently downloading full history.

## Transport support

| Transport | Engine | Credentials | Server verification |
| --- | --- | --- | --- |
| HTTPS | go-git | Username and token/password | TLS certificates are verified by default |
| SSH | In-process Go SSH | Private-key bytes or path, optional passphrase | Strict `known_hosts` or application callback |

Git repository operations run through go-git and in-process Go SSH; GitOps does not invoke system Git, OpenSSH, or ProcessKit's process-execution APIs. Authentication, host verification, ref resolution, network, timeout, and cancellation errors are returned directly without retrying through another engine. This avoids masking credential, host-verification, or repository-permission failures.

### Outbound proxy support

`Config.ProxyFor` supplies a proxy policy for HTTP(S) Git operations and provider credential API requests. If the callback is unset, GitOps uses the process HTTP proxy environment. A configured callback must return a resolved `system`, `custom`, or `direct` policy; callers must resolve `inherit` first.

| Mode | Behavior |
| --- | --- |
| `system` | Uses Go's HTTP proxy environment variables and honors `NO_PROXY`. |
| `custom` | Uses the proxy URL in the policy. |
| `direct` | Connects directly without a proxy. |

Proxy URLs support `http://`, `https://`, and `socks5://`. ProcessKit's `processkit/proxy` package validates and normalizes them, including SOCKS share links. For example, `socks://dXNlcjpwYXNz@proxy.example:1080#work` normalizes to `socks5://user:pass@proxy.example:1080`. Base64-encoded `username:password` credentials and optional `#label` fragments are supported; labels are removed. GitOps applies the normalized URL through Go's HTTP transport. `socks5h` is unsupported.

Git SSH uses in-process Go SSH but does not use `Config.ProxyFor` and currently supports direct connections only; SSH proxies, ProxyJump, and ProxyCommand are unsupported. GitOps does not parse general proxy subscription formats such as `ss://`, `vmess://`, `vless://`, `trojan://`, or Clash YAML.

## Progress, diagnostics, and task logs

Pack receipt and final-index heartbeat events share `Config.CloneProgressInterval` (default: `3 * time.Second`; negative values are rejected). Final byte totals and phase transitions are immediate. `BytesPerSecond` is the average pack payload rate and `Elapsed` is its transfer/index duration. Remote compression messages keep their existing cadence; no overall clone percentage or ETA is inferred.

`ProbeRequest`, `CloneRequest`, and `CredentialTestRequest` accept an `OnEvent` callback for structured progress and safe diagnostics. `CloneRequest.OnProgress` also reports the engine, phase, percentage, received/total object counts, and bytes received. The caller owns task-log persistence and user-facing formatting.

Error messages and `Diagnostic` do not include raw process output or credentials. GitOps implements provider API routing and authentication checks; callers remain responsible for credential storage and lookup. `ErrorCode` returns a stable, redacted error classification.

```go
result, err := client.Clone(ctx, gitops.CloneRequest{
    URL:         repositoryURL,
    Destination: checkoutPath,
    Ref:         "main",
    Depth:       1,
    SparsePaths: []string{"cmd", "internal/source"},
    OnEvent: func(event gitops.OperationEvent) {
        if event.Kind == gitops.EventProgress {
            reportProgress(event.Percent, event.ReceivedObjects, event.TotalObjects)
        }
    },
})
```

## Local verification

```sh
go test ./...
go vet ./...
```

The default test suite needs no external repositories or credentials. It covers provider API routing and redirect rejection, request/repository credential precedence, HTTP, HTTPS, and SSH operations, unknown SSH host-key rejection, branch/tag/commit resolution, sparse worktree materialization, and clone destination cleanup after failures. GitHub Actions runs `go test ./...` and `go vet ./...` on Windows and Linux using the Go version declared in `go.mod`.

## Optional external compatibility tests

Provide test repositories through one of these environment variables: `GITOPS_TEST_GITHUB_URL`, `GITOPS_TEST_GITLAB_URL`, `GITOPS_TEST_GITEA_URL`, `GITOPS_TEST_GITEE_URL`, or `GITOPS_TEST_PRIVATE_URL`. Each accepts optional `_REF`, `_USERNAME`, `_TOKEN`, `_PASSWORD`, and `_SSH_KEY_FILE` variables. Supply private credentials through your approved secret store or CI secret injection; the test reports only redacted error categories. By default, tests probe and clone the configured URL, then compare the resolved commit; each case has a 45-second timeout. Cases are skipped when no URL is configured.

Private-repository cases can be expanded with `GITOPS_TEST_PRIVATE_REF_MATRIX=1` (default ref, branches, tags, and commits), `GITOPS_TEST_PRIVATE_NEGATIVE=1` (missing/wrong credentials and refs), or `GITOPS_TEST_PRIVATE_USER_API=1` (GitLab user-profile API, which skips repository probing and cloning in that case). The ref matrix uses a 2-minute timeout.

For SSH, set `GITOPS_TEST_PRIVATE_URL` to an SSH clone URL, such as `git@git.example.org:team/repo.git`, and provide a private-key file. Set `GITOPS_TEST_SSH_DISCOVERY=1` to enable local SSH key discovery or `GITOPS_TEST_SSH_USER_KNOWN_HOSTS=1` to enable the user's `known_hosts`. Unknown keys are rejected by default; applications that explicitly enable trust on first use record unknown keys and continue rejecting changed keys.

## Local repository analysis

Local operations share the existing `Client`, require no system Git, and expose no go-git types:

- `InspectRepository(ctx, LocalRequest)` reads repository root, HEAD, branch, bare, and unborn state. Subdirectories and linked worktrees are supported.
- `ResolveCommit(ctx, ResolveCommitRequest)` resolves local branches, tags, and commit expressions and returns ordered parent IDs. An empty Ref means HEAD.
- `ChangedFiles(ctx, ChangedFilesRequest)` returns sorted slash-separated repository-relative file changes.

Select exactly one Mode: `ChangeBetweenCommits` requires From/To; `ChangeSingleCommit` requires Commit and compares its first parent (or an empty tree for a root commit); `ChangeWorkingTree` accepts no references and combines staged, unstaged, and untracked changes while respecting ignore rules. Renames reuse engine similarity detection and contain OldPath/Path. Deletions contain only OldPath; additions and untracked files contain only Path; modifications contain both with the same value.

These operations do not fetch, access the network, or modify HEAD, the index, or worktree files. Missing shallow parents produce errors instead of being treated as root commits. Timeout follows existing requests; OperationError preserves cancellation, timeout, invalid-ref, and repository-not-found classifications. Non-interruptible filesystem calls check context on completion.

```go
changes, err := client.ChangedFiles(ctx, gitops.ChangedFilesRequest{
    Path: checkoutPath,
    Mode: gitops.ChangeBetweenCommits,
    From: "main",
    To:   "feature",
})
```

### SSH private-key file boundary

`Config.SSHPrivateKeyRoot` optionally confines explicitly configured key files to an allowed directory. Empty preserves existing full-path behavior. Relative key paths resolve under this directory; escapes through parent paths, symlinks and Windows junctions are rejected by the rooted file handle. Inline private keys are unaffected. File reads are limited to 64 KiB. Structured `git_ssh_key_*` diagnostics distinguish missing files, denied access, unsafe paths, non-regular files, oversized files, invalid keys and missing/incorrect passphrases. Diagnostics omit private-key content and absolute home paths.
