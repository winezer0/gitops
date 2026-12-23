# 实施记录

## 统一 HTTP Git 代理策略（2026-12-18）

- 将 `Config.ProxyFor` 从裸 URL 回调改为 ProcessKit 的 `proxy.Policy`；这是有意的公开 API 破坏性变更，调用方应统一返回已解析的 `system`、`custom` 或 `direct` 策略，GitOps 拒绝未解析的 `inherit`。回调为空时保留原有行为，使用进程代理环境；SSH 传输绕过 HTTP 代理策略。
- go-git 的空 `ProxyOptions` 会隐式使用环境代理，因此不能表达 `direct`。GitOps 为受控 HTTP/HTTPS 协议克隆独立的 `http.Transport`，依据请求上下文选择 ProcessKit 校验后的自定义代理、`http.ProxyFromEnvironment`（含 `NO_PROXY`）或直连；没有修改全局默认传输。凭证 API 使用相同策略解析。
- 自定义代理 URL 的格式校验和 SOCKS 分享链接归一化由 ProcessKit 提供；GitOps 仅负责把解析后的策略应用到 HTTP 请求。SSH 代理仍不在 GitOps 当前能力范围内。
- 定向验收覆盖策略规范化、HTTP/SOCKS 自定义代理、`system` 环境代理及 `NO_PROXY`、`direct` 旁路、请求上下文传递和引用/克隆回归；不运行全量测试或 race 测试。

## Concurrent protocol discovery (2026-12-15)

- `Config.ProbeTransportsFor` opts scheme-less URLs into protocol discovery. The application chooses permitted transports and resolves one credential for each repository protocol; HTTP requires explicit inclusion. Individual candidates disable transport fallback to avoid duplicate work or credential crossover.
- Probe and pre-clone discovery share the same implementation. Candidates share one deadline and global/per-host connection limits (32/4 across clients). The first candidate that successfully resolves the requested reference wins immediately; remaining candidates are canceled without waiting for their natural timeout or cleanup. Buffered results and a closed event gate let canceled workers release resources without sending late callbacks. All failures are aggregated when no candidate succeeds.
- `ProbeResult.Attempts` records each candidate, including candidates canceled after selection. The successful repository URL, including `.git` suffix retries, is used for clone. Explicit authentication fallback now also returns the actual successful transport URL instead of the original address.
- Targeted tests cover a stalled TLS handshake alongside a real SSH Git server, real SSH clone and origin verification, an unresponsive credential callback, shared deadlines, parent cancellation, policy before credential lookup, escaped paths/ports, credential isolation, and limiter cleanup. No full suite or race run was requested.

## HTTP Git 仓库（2026-12-15）

- 显式 `http://` 地址与 HTTPS 共用现有解析、认证、探测和克隆入口；未新增平行 API。HTTP 使用同一受控 go-git HTTP 传输和主机重定向校验；HTTPS 到 HTTP 的降级仍被拒绝。
- 原 `FallbackSSHOnHTTPSAuthFailure` 直接更名为 `FallbackGitTransportOnAuthFailure` 并迁移调用方，HTTP/HTTPS 认证失败时可按原策略尝试 SSH；SSH 的备用传输仍为 HTTPS。此项为源码破坏性变更，不保留兼容字段。
- 显式 HTTP URL 可携带配置的凭证，传输为明文；自建服务可显式配置 HTTP 用户 API 地址，未配置时仍默认 HTTPS。无协议输入的默认解释由集成方决定，TanSpec 仍默认补为 HTTPS。

## Git 凭证与仓库权限诊断（2026-12-15）

- `TestHostCredential` 的成功只表示服务商用户 API 接受令牌并允许读取用户资料；实际仓库读取权限由 `Probe` 针对指定仓库验证。
- HTTP(S) 认证失败后 SSH 回退成功的诊断会明确 HTTP(S) 仓库认证失败，并提示用户 API 测试不能证明仓库读取权限；不新增凭证校验入口或重复认证实现。

## SSH 首次信任与诊断（2026-12-15）

- API 收口移除仅为兼容保留的 `Config.UseCredentialHelpers`、`Config.CredentialFor`、`ErrCredentialHelpersUnsupported`、`EventProcess` 和 `ProcessSnapshot`；移除只包装 `Probe` 的 `TestCredential`。这些是源码破坏性变更，调用方统一改用 `CredentialForRepository`、请求级 `Credential` 和 `Probe`，不保留适配层。
- `TestHostCredential` 保留独立入口，因为它验证主机认证与服务商用户 API，不验证仓库可读性；凭证由 `CredentialTestRequest.Credential` 显式提供。
- `Config.SSHTrustOnFirstUseFile` 是唯一新增的公开配置入口；未设置时维持严格主机密钥校验。设置后仅记录未知主机，持久化失败或已信任密钥变化均拒绝连接。已有用户 `known_hosts` 和显式信任源先于首次信任生效。
- 首次记录经请求事件通道发出 `git_ssh_host_key_first_trusted`；主机密钥变化、未知密钥及写入失败分别产生稳定诊断码。内部 `authMethod` 与 `sshHostKeyCallback` 直接扩展参数并迁移全部调用方，不保留平行的兼容入口。
- 同进程并发首次连接由锁序列化，文件在每次握手时重新读取。跨进程共用信任文件时尚无跨进程锁，部署应避免多个写入者共享该文件。

## 克隆清理与事务失败边界（2026-12-01）

- 克隆暂存目录的延迟清理由忽略 `RemoveAll` 错误改为合并原始操作错误与清理错误；公开错误仍通过 OperationError 脱敏，原始 PathError 可沿错误链查询。
- 重命名、暂存清理、发布后备份清理复用同一 Windows 文件占用重试策略；清理与回滚不继承已取消的调用 context，但保留十次及等待上限。持久占用最终明确报错，不能保证所有目录一定清理成功。
- 发布事务仅增加私有文件操作注入参数，生产使用 os.Rename/os.RemoveAll，测试可在真实目录上精确注入备份后取消、发布失败、恢复失败及备份清理失败；没有全局测试钩子或新公开 API。
- 恢复失败保留原始备份路径及两条错误链，测试验证恢复副本内容；备份清理失败时明确保留已发布的新目录和原始备份。
- Windows `go test . -race -cover -count=1 -timeout=5m`、`go vet ./...` 通过，包覆盖率 74.9%，存量低于 80% 的缺口仍如实保留。新增事务与清理边界、原有真实克隆失败清理均通过；没有重复整个克隆、忽略最终失败或弱化原断言。
- 首轮 Windows 备份位置断言直接用原始路径匹配 `%q` 格式化消息而失败，原因是反斜杠被转义；改为完整格式化消息精确比较，并同时验证两条错误链及磁盘备份内容，不再使用未经转义的路径子串断言。

## Windows 克隆发布与错误分类（2026-11-30）

- MGSAST 重复真实 HTTPS 克隆曾在默认分支、标签和提交范围的不同阶段失败；错误链定位到发布阶段 `os.Rename` 返回的 `*os.LinkError`，底层为 Windows access denied。提交父节点校验本身正确。
- `net.Error` 不能独立证明网络故障：本地 `os.PathError`、`os.LinkError` 也实现该接口。先将本地不存在归为 not_found，其余本地文件错误归为 internal，不标记网络重试；保留原始错误链及脱敏显示。
- 仅在 Windows 对 access denied、sharing violation、lock violation 重试目录重命名，最多 10 次、递增等待合计 1.125 秒。永久错误直接返回，等待响应 context 取消。该措施覆盖外部短暂占用，不声称已证明某个特定进程持有句柄。
- 发布、备份及回滚共用重命名策略；回滚脱离已取消的调用 context，但仍受次数上限限制，双重失败保留两条错误链和备份位置。不得重试整个克隆或吞掉最终失败。
- 非仓库 fixture 迁至用户缓存目录，避免固定 GOTMPDIR 位于 Git 工作区时继承父仓库。合法子目录发现契约保持不变。
- Windows 验证：`go test ./... -race -cover -count=1 -timeout=10m` 和 `go vet ./...` 通过；包覆盖率 74.7%，为当前整个 GitOps 包的实测值，未达到 mgcodesec 通用规范的 80% 参考线，不宣称覆盖率达标。新增错误分类、重试次数、取消、真实目录替换与回滚回归均通过。Linux 验证由现有 CI 执行。
- 通过临时独立 go.work 引用本地源码，MGSAST `go test ./auditflow/sourcefs -run '^TestGitPreparation$' -count=10 -timeout=5m` 连续十轮通过（65.222s），覆盖真实 HTTPS 克隆、根提交缺失 base、显式范围、标签、分支和失败清理；临时 workspace 已清理，主工作区 go.work 未改动。

## 本地仓库能力

- 仅新增 InspectRepository、ResolveCommit、ChangedFiles 三个公开入口，复用现有 Client、Timeout、OperationError；不暴露 go-git 类型，不增加 CLI 回退。
- 工作区和提交比较均返回仓库相对路径；扫描范围、删除过滤、忽略目录归调用方。
- 本地操作只读，不 fetch、不更新索引或检出文件。提交比较支持根提交及首父提交；工作区比较包括暂存、未暂存、未跟踪文件。
- 检出、工作区校验和新增接口共用仓库打开及提交解析逻辑。重命名检测复用 go-git DetectRenames。

## 已验证的底层差异及修复

- go-git 状态将已暂存重命名拆为删除和新增；直接映射状态无法保留来源。改为结合 HEAD 树和索引，复用引擎的重命名检测。
- 删除后重建文件时，状态会覆盖为 ??。先尝试判断 Deleted+Untracked，真实测试证明该信息已丢失，不再依赖状态码恢复；结合 HEAD 中是否存在原文件判断为修改。
- DetectDotGit 的父目录探测不能直接识别裸仓库。先精确打开指定位置，仅在仓库不存在时执行父目录探测。
- PowerShell 默认管道编码会损坏脚本中的中文。文档写入统一显式启用 UTF-8，并回读验证。


## CI fixture isolation (2026-11-29)

- The HTTPS-to-SSH integration fixture previously used the operating system temporary directory without isolating the user home. This accidentally passed where temporary files were under the real home, but failed the existing SSH configuration containment policy on hosted runners. Reuse `prepareSSHHome` so discovery and keys stay inside an isolated home; preserve production containment and its rejection regression.
- Windows can return a different spelling of the same temporary directory through repository filesystem normalization. Compare directory identity with `os.SameFile` rather than raw path text, while preserving commit, branch, and linked-worktree assertions. Missing paths and non-directories still fail.
- Targeted regression: SSH fallback probe/clone, local repository inspection, linked worktree inspection, and SSH include containment/cycle/file-limit tests passed locally. Cross-platform acceptance is provided by the existing Linux/Windows CI matrix.

## 主机 HTTP 协议与仓库后缀（v0.0.11）

- Credential.HTTPTransport 是调用方提供的 HTTP/HTTPS 偏好，空值保持 HTTPS；显式仓库 URL 与显式 APIURL 优先。无协议仓库地址先按 HTTPS 解析主机并读取凭证，再按偏好确定实际传输。
- SSH 回退沿用原有资格判断，目标协议来自同一凭证偏好。HTTP(S) 引用读取失败时仅对无 .git 路径重试一次，成功结果携带实际 URL；克隆对同类失败使用相同候选。
- 验证：本地 Git HTTP CGI 仓库的无后缀 500、带后缀成功场景覆盖探测与克隆；`go test ./...` 通过。
\n\n## Git 引用上限与 HTTP 状态诊断（2026-12-15）

- `ProbeRequest.MaxReferences` 按 `branch`、`tag`、`other` 类别分别限额，计数仍反映服务端公布的总量，避免其他引用耗尽标签返回配额。
- 仓库探测和主机用户 API 认证结果通过 `Diagnostic.HTTPStatusCode` 返回 HTTP 状态码；TanSpec 可据此给出本地化原因。只返回状态码和分类说明，不显示响应正文。\n- HTTP 仓库状态码从 go-git 的认证、授权和 HTTP 响应错误中提取；不包装 `http.Transport`，保留 go-git 对 CA 证书和代理的配置能力。\n

## Git suffix retry diagnostics (2026-12-15)

- Probe and Clone retain the suffixed attempt result, including authentication failures, so HTTP 500 from the original URL cannot mask HTTP 401 or prevent SSH fallback.
- Regression covers HTTP 500 followed by HTTP 401 for both operations. Private API token acceptance does not establish Git Basic authentication support.


## SSH 回退固定为 HTTPS（2026-12-15）

- 移除 SSH 回退协议选择，SSH 回退固定使用 HTTPS，旧 SSH 配置中的 HTTP 偏好不再生效。HTTP Token 自身的协议路由保持有效。
- TanSpec 主机凭证标题复用现有帮助组件，解释 GitLab 8.1.2 Private Token 与 Git HTTP 的兼容限制及 SSH 使用方式。

## SSH repository failure diagnostics (2026-12-15)

- Root cause: the in-process SSH transport drained stderr to io.Discard and returned only the advertised-reference decoder error. GitLab missing-project replies therefore became git_remote_failed / internal.
- The transport now drains stderr into a bounded 8 KiB tail. On reference decoding failure it terminates the unusable transport, joins the exit/stderr workers, and maps recognized repository-unavailable messages to the transport repository-not-found sentinel while preserving decoder/exit causes. Raw remote stderr is not exposed in diagnostics. Cancellation and deadlines take precedence; unknown failures retain their original error chain.
- Alternatives rejected: text matching in TanSpec would duplicate transport policy and cannot recover discarded stderr; exposing arbitrary remote stderr would leak untrusted server text.
- Verified with deterministic SSH fixtures (missing project, unknown failure, deadline, cancellation), buffer bounds, existing SSH tests, and read-only live probes using local SSH identity discovery. The original error path produced git_remote_failed; the fixed path produced repository_not_found; an accessible control produced git_probe_succeeded. Live tests accept URLs via environment variables and contain no private host literals.
- No release, commit, or dependency update was performed. TanSpec validation used a temporary modfile pointing at this local checkout.
### SSH diagnostic lifecycle refinement

- Close now interrupts the connection before acquiring the operation mutex, avoiding a deadlock with an in-flight reference read. Startup failures use the same resource cleanup path; cleanup joins both the command-wait and stderr workers and remains repeatable.
- Replaced the initial prefix capture and passive remote-exit wait: stderr retains the latest 8 KiB, and protocol failure terminates the unusable connection before worker joins. This avoids waiting for a remote exit status that may never arrive. No arbitrary diagnostic grace timer was added. Only already-received server diagnostics can be recovered; a server that sends no useful diagnostic retains the generic classification.
- Extended deterministic SSH fixtures cover large stderr with a trailing repository error, EOF without remote exit status, rejected exec requests, concurrent Close during a read, timeout, and cancellation. Existing SSH/clone/credential tests pass; live missing and accessible repository controls and TanSpec probe mapping also pass using a temporary modfile. Full suite and race tests were not run.
- Changes remain local and unpublished; the formal TanSpec dependency is unchanged.
### Full and race acceptance (2026-12-15)

- GitOps go test ./... -count=1 and go test -race ./... -count=1 both pass on the final local revision.
- The first race run exposed a deadline-classification timing gap, not a reported memory race: socket timeout could precede publication of ctx.Err(), causing git_remote_failed. The transport now records its effective connection deadline and checks deadline expiry on decoder failure after honoring explicit context errors. The SSH transport race regression passed 10 repetitions after this correction, followed by passing full normal/race runs.
- TanSpec full backend tests using the temporary local dependency passed. Its initial full race run failed in internal/server; an isolated filtered server race rerun produced no matching failure or race lines. That initial failure is not resolved or attributed here. Frontend full tests reported 436 passes and 5 failures in the batch-probe/modal tests; these are outside the SSH transport fix and are not claimed as passing.
- No release or formal dependency update was performed.
### v0.0.14 release

- Publish the verified SSH repository diagnostic and session lifecycle fixes as v0.0.14 after user authorization. Full normal and race tests passed on the final source revision. TanSpec adoption is a separate step; its formal dependency is not modified by this release.
## Windows partial checkout (2026-12-16)

- Root cause: repository filenames containing question marks or colons cannot be checked out on Windows. Earlier SSH-stderr speculation was ruled out by unwrapping the original filesystem error. Invalid-name errors now have checkout-specific diagnostics.
- CloneRequest.AllowPartialCheckout explicitly permits omission of Windows-incompatible paths. CloneResult.Incomplete and SkippedPaths expose the incomplete source; a diagnostic is emitted. Valid trees still use standard Git checkout. Partial exports remain dirty and cannot pass clean-checkout reuse validation; pinned revisions determine the exported tree and HEAD. Sparse paths and recursive submodules are unsupported in this mode. Other IO errors and unsupported symlink export remain fatal.
- Verified deterministic invalid-path exports, normal clone and pinned-commit controls, clone cleanup and SSH regressions. Real repositories were cloned through the TanSpec adapter with 4 and 1 paths omitted. Full-suite and race tests were not run.

## Safe underlying error feedback (2026-12-16)

- Diagnostics now add bounded, UTF-8-safe details for typed filesystem, DNS, network, OS, and standard stream errors. Filesystem details retain the operation and affected paths; URL credentials and secret assignments are redacted, controls normalized, and arbitrary remote error text or HTTP bodies are withheld. Error causes remain available through Unwrap.
- Local missing paths receive git_filesystem_failed instead of a misleading repository-not-found diagnosis. Checkout phase survives outer operation wrapping.
- Verified strict Windows clone of the original failing SSH repository: git_checkout_path_unsupported, checkout phase, and the actual unsupported filename are returned. Targeted tests cover nested wrappers, missing paths, redaction, UTF-8 length bounds, stream truncation, clone cleanup and existing auth redaction.

## Avoid misleading not_found errors (2026-12-16)

- Root cause: the original classifier treated any text containing not found as repository absence and also classified missing local files as not_found. A second pass over OperationError used its category-only Error() string, losing the classified cause when generating diagnostics.
- Removed text-based not_found inference. Repository absence now requires typed Git transport/local-repository/no-references evidence or an existing structured classification. Missing local files are internal filesystem failures with their existing path-specific diagnostic. Previously classified operation errors retain their kind and retryability when diagnostics are generated.
- Targeted tests cover missing objects/references, unstructured repository text, local files, typed remote failures and wrapped categories, plus SSH, clone cleanup, suffix retry and TanSpec adapter regressions. The newly reported task itself was not replayed because its repository and underlying cause were not provided.

## SSH repository suffix retry (2026-12-16)

- Root cause: gitSuffixCandidate excluded SSH entirely, while cross-protocol fallback invoked the engine directly and bypassed suffix handling. SSH URL and SCP-style candidates now append .git once only after typed remote repository-not-found evidence. Existing suffixes, auth/host-key/network/deadline/local-file failures do not retry. Username, host, custom port, and path form are preserved.
- Probe and clone share suffix orchestration with cross-protocol fallback. A successful retry carries the effective URL into the result and clone origin. Candidate preparation re-applies host and credential policy. HTTP(S) eligibility remains unchanged.
- Deterministic SSH fixtures accept only a suffixed path and verify both probe and clone, materialized files, and origin validation. A separate HTTPS-to-SSH fallback control requires the suffix retry. Existing HTTP suffix, normal SSH, failure cleanup, and TanSpec adapter regressions pass. No full suite or race tests were run. The live Ad/muses repository remains unverified because both SSH paths were rejected for the current local identity; live HTTP without suffix returned 500, while the suffixed path reached authentication.


## 2026-12-16: GitOps owns configured credential selection

- Root cause: TanSpec implemented host/default protocol selection while GitOps independently resolved local SSH identities, so integrations could bypass configured priority and maintained duplicate retry rules.
- Decision: move the ordered plan and execution into GitOps Config.CredentialsByHost / DefaultCredentials, shared by Probe, Clone and recursive submodules. Explicit request credentials still win. Host identities precede defaults; only absence of applicable configured identities permits the resolver/local-discovery path. Configured failures never switch to local SSH. Local discovery remains opt-in.
- TanSpec now maps configuration, invokes GitOps, and maps results/events. Checkout reuse consumes GitOps.PlanCredentials. Removed TanSpec auth_plan.go and auth_execution.go rather than maintaining two policies.
- Retry boundary: authentication/missing credentials/remote repository unavailable may advance the configured plan; network/TLS/filesystem/reference/host-key failures stop. Attempts share a deadline; child clones use transactional workspace cleanup before another identity is tried. Explicit HTTPS/SSH does not downgrade to HTTP and custom protocol ports are not guessed.
- Rejected approach: treating any non-nil credential callback as permission to fall back to local SSH caused host-policy regressions and violated configured-identity ownership; callback presence no longer grants that fallback.
- Diagnostics correction: explicit SSH host-key-store failure must precede generic filesystem classification, preserving the host-key error code. Aggregation keeps typed causes and safe error details, without exposing arbitrary raw messages.
- API impact: additive GitOps Config fields, ProtocolCredentials, CredentialAttempt and PlanCredentials. Existing no-scope callers retain resolver behavior; configured HTTP identities no longer silently switch to local SSH. No package split: credential planning/execution orchestrate existing root GitOps contracts without introducing new dependencies.
- Verification: GitOps targeted credential/auth/SSH/probe/clone/checkout/suffix/submodule tests passed (68.4% package statements in that selection); additional configured-child ordering test passed. TanSpec internal/source/git passed (85.3% statements), TestSCAPipeline selection passed, cmd/tanspec compiled. go vet for GitOps root and TanSpec internal/source/git passed. No full-suite/race or new corporate-server acceptance was performed for this migration.
- Delivery: paired fix/credential-priority worktrees preserve the ../gitops replacement. Merge and worktree cleanup require user confirmation per root AGENTS.md; no remote push is part of this change.
## Clone cancellation ownership and phase diagnostics (2026-12-16)

- Root cause: go-git v5.19.3's filesystem pack writer can return from index-close errors before closing its pack reader/writer. A real HTTPS clone timed out and could not remove tmp_pack until process exit. Remote compression reaching 100% is not a completed checkout.
- Keep resource ownership in GitOps' existing clone filesystem rather than modifying the module cache or importing a dependency fork. Each engine call tracks and idempotently closes its own files after synchronous transfer/indexing/checkout returns, before client publication or staging cleanup. Local Read/ReadAt/Write also observe cancellation; Close remains available after cancellation.
- Transfer/indexing and checkout run separately. Validation and workspace publication emit their own phases. Parent deadlines cap the reported clone budget, and the size monitor's deadline does not overwrite a more specific engine error. Total deadlines remain finite and shared; this change does not add an idle-timeout policy or silently extend configured deadlines.
- Cleanup has an independent bounded retry budget. A typed secondary failure preserves both error causes while retaining the original diagnostic category and phase, with a bounded safe cleanup warning. Timeout wording identifies an operation deadline rather than assuming the remote is unresponsive.
- Responsibility review: the new private resource owner belongs to the existing clone/workspace lifecycle; no public API, dependency direction, or package boundary changes. client.go already exceeds the preferred 500 lines; only phase/budget orchestration was added there, while file ownership stays in clone_resources.go.
- Targeted regression tests cover actual corrupt/truncated pack writer failures, same-process rename/delete, cancellation, parent deadlines, publication/rollback, sparse/pinned/partial checkout, SSH, suffix retry and safe diagnostics. The selected tests cover 56.6% of the root package statements, not a full-suite coverage measurement.

- Final live acceptance with the existing TanSpec git.imgo.tv PAT: a 15-second clone deadline failed cleanly in fetch_and_index, retaining the timeout category and phase, with no staged files left behind. With a 900-second budget, antman completed in 258.213 seconds at c5d1b05eaeebef9c14ef5596bd447bcaba37da2a, skipped zero paths, and reported 1,576,185,858 bytes. Published HEAD, git fsck --connectivity-only and clean git status were verified. Test-owned clone directories were removed in the same process. PAT remained in memory; credentials/configuration were not changed. The running TanSpec service was not restarted.

## Integrating credential priority with clone lifecycle fixes (2026-12-16)

- Integrated main commit 13eea1d with credential-priority commit 3774fec in the existing isolated GitOps worktree. Preserved both implementation histories in the documentation conflict.
- Resolved a semantic overlap: configured-credential aggregation must retain the underlying clone failure phase and must not append an already-present HTTP status. Added a regression test for safe timeout diagnostic propagation through executeCredentialPlan.
- Acceptance uses the new GitOps scoped host credential API directly, with local SSH discovery enabled but an absent SSH directory and a resolver that fails the test if called. This verifies configured identities take precedence without consulting local identity sources. PAT is supplied only through process memory/environment, never persisted by the test.
- Targeted credential/authentication/clone/checkout/SSH/suffix/submodule/lifecycle/security tests passed (60.5% root-package statement coverage for that selection); new diagnostic regression passed; go vet passed. No full-suite execution or race run is claimed.
- Only GitOps is being merged. TanSpec branches, existing source/frontend modifications, and its running service are unchanged by this integration. Branch/worktree cleanup and remote publication are outside this request.

- Integrated live acceptance passed: configured host PAT clone timed out cleanly at 15.007 seconds with fetch_and_index preserved and no staging remnants. The 900-second run completed in 463.836 seconds at c5d1b05eaeebef9c14ef5596bd447bcaba37da2a, size 1,576,185,858 bytes, no skipped paths. Published HEAD, object connectivity and clean worktree were verified. The resolver was never consulted. All-package compilation also passed.

## Default-branch clone scope and pack progress (2026-12-16)

- Recurring timeout investigation: remote compression reaching 100% did not mean transfer/indexing had finished. Empty refs previously shallow-fetched every branch (28 tips for tbo).
- Default clones now fetch one branch. Pinned commits matching advertised branch tips also use one branch, including TanSpec probe-pinned requests. Historical commits retain their previous retrieval path: blindly enabling SingleBranch broke TestCloneResolvesOlderCommitSHA and was rejected.
- Count actual accepted pack bytes through the storage PackfileWriter interface, report average bytes/s and elapsed time, and emit bounded-frequency final-index waiting events. Serialize callbacks from remote and local progress producers. TanSpec preserves these metrics in stage logs. No timeout increase or credential change.
- Targeted default/pinned/history/tag/checkout/cleanup tests, observer log tests, vet, and package/command compilation passed. Live failing-repository acceptance is tracked in this task conversation.

- Live acceptance with TanSpec stored PAT and unchanged 15-minute budget, sequential execution: tbo completed in 7m49.5s, commit 4c3e9eda069951a7a5d2e495fffff7348eb395da, complete checkout plus native Git connectivity/status checks passed. wbo still hit the real 900s budget while receiving pack data; last 30-second log showed 1,819,901,952 bytes at 14m34s. No file-in-use cleanup warning. Thus narrowing scope is not a guarantee that large repositories fit this budget; it must not turn an unfinished clone into success.

## Consistent clone progress cadence (2026-12-16)

- Config.CloneProgressInterval controls pack receipt and final index heartbeat cadence, defaulting to three seconds. Negative values are rejected by NewClient. Zero retains the shared default, including direct engine callers. TanSpec inherits this default and keeps its existing three-second UI log polling; no second log throttle was introduced.
- Final received-byte notification, phase transitions, completion and errors are not held by the periodic interval. Remote compression/sideband text keeps its existing reporting behavior; this setting controls local pack receipt/index metrics only.
- Targeted default/custom cadence, terminal notification, index heartbeat shutdown, clone scope/history and TanSpec progress/credential adapter tests passed; GitOps vet passed. Running services were not restarted and these edits have not been pushed.

## SSH key file diagnostics and confinement (2026-12-16)

- Root cause: filesystem checks lived in TanSpec while parsing lived in GitOps; generic setup errors discarded key-specific diagnostics. GitOps now owns bounded file reads, rooted path resolution and key parsing; TanSpec owns product filename validation and supplies the allowed root. This keeps a single filesystem implementation in the existing credential capability, without a new package or interface.
- Additive optional Config.SSHPrivateKeyRoot preserves unrestricted explicit paths when empty; inline keys remain supported. Root.Open prevents path escape through symlinks/junctions. Local setup failures are non-retryable invalid_input with safe structured diagnostics, not repository not_found.
- ParsePrivateKey first detects missing passphrases before decryption; the prior go-git constructor blurred missing and wrong passphrases. Credential attempts preserve structured messages while still enriching HTTP status; an early-return approach was rejected because it lost HTTP 403 detail.
- Acceptance: targeted SSH/credential/configuration/filesystem diagnostic tests and go vet passed. Windows junction escape rejection was exercised; symbolic-link creation lacked privilege. Permission denial used a typed synthetic error, not a real ACL change. No full/race suite or external corporate clone was run.

## Strict configured credential scopes (2026-12-16)

- Unified TanSpec credentials require a host identity to override the common identity on the same protocol. Existing PlanCredentials always queued broader scopes, so a rejected dedicated credential could silently change accounts.
- Config.StrictCredentialScopes selects the nearest configured scope per protocol (host:port, hostname, default). The default retains existing ordered retries for other consumers. Different configured protocols remain candidates; configured failures never activate local discovery. Selection stays in GitOps rather than a TanSpec retry loop.
- Table-driven tests verify strict and legacy ordering, host:port precedence, mixed protocols and unmatched-host defaults. Selected credential/auth-plan tests and go vet passed; no full suite or race run. TanSpec integration verifies actual local HTTP probe/clone with dedicated and common credentials plus failure diagnostics.

## Live clone workspace size monitoring (2026-12-17)

- Root cause: go-git normally renames `tmp_pack_*` when publishing an indexed pack. The concurrent GitOps size walk could enumerate the old name and then receive ENOENT from DirEntry.Info. The monitor treated that as a fatal filesystem failure and canceled the clone. Linux reproduction required only pack renames, without deleting the workspace or sharing destinations between clones; Windows rename stress did not expose the same behavior.
- `workspace_size.go` owns one size-accounting implementation with explicit live and strict policies. Only live scans tolerate vanished child entries, including child-directory read errors; the root must still exist as a directory. Missing roots, root replacement with a file, permission errors, other I/O errors, cancellation and observed size-limit violations remain failures. There is no filename-prefix exception, blanket filesystem-error suppression, clone retry, or new public API/configuration.
- Live measurement is best effort while files change. After the engine and monitor have stopped, Client.Clone performs one strict, context-aware bounded walk before publication, returning its byte count instead of performing a second full walk. A transiently missed file cannot bypass the final size check. Reused-checkout size reporting shares the strict measurement implementation; existing reuse policy remains unchanged.
- Responsibility review: size monitoring stays within the existing clone/workspace capability; workspace.go retains publication/cleanup and client.go only orchestrates the final strict check. The existing root package remains cohesive despite exceeding the file-count warning; no new package, public dependency or module-cache modification is introduced.
- Verification: the Linux pack-rename regression failed on the original implementation and passed after the fix; the final regression and public Client.Clone acceptance cases passed three consecutive Linux/WSL runs. Public clone tests inject oversize data or remove the root at workspace_validation and verify rejection before destination publication, while a successful control verifies persisted size. Unit tests cover live/strict rename behavior, final oversize rejection, exact limits, cancellation, vanished children, root removal/replacement, typed permission errors and I/O failures. Permission denial was injected, not verified through operating-system ACL changes.
- Windows targeted command: `go test -mod=readonly . -run '^Test(Workspace|MeasureWorkspace|CloneDestinationAndSizeLimits|ClientCloneCleansDestination|ClonePhaseCancellation|CloneResources|GoGitProbeCloneAndRefs|ReferenceAndCloneMatrix|GoGitSparseClone|PartialCheckoutMaterializes|DefaultCloneOnly|CloneTransfer|CloneProgress|CheckoutAndValidate|ProbeAndCloneUseVerified|SSHProbeAndCloneUseVerified)' -count=1 -cover -timeout=2m` passed with 37.5% root-package statement coverage for that selection. Additional `TestClientCloneChecksFinalWorkspaceSize` and the refactored HTTP fixture passed on Windows and Linux. Linux also passed the matching targeted selection; Windows-only partial checkout was skipped there. `go vet .` passed. These are targeted checks, not full-suite coverage or race acceptance.
- Downstream: a temporary go.work generated by `go work init` linked the working GitOps source to TanSpec. `go test -mod=readonly ./internal/source/git -run '^(TestFetcher|TestProberAndFetcherWorkWithInProcessGitClientAndDisabledSSRF|TestSSHTrustOnFirstUseSupportsCredentialProbeAndFetch)' -count=1 -cover -timeout=90s` passed (59.4% statements for that selection). Handwritten forward-slash Windows workspace paths initially failed module matching; native go work init corrected the validation setup. Temporary workspaces were removed. TanSpec go.mod/go.sum and its running service were not changed; database/log/lease timeout remediation and corporate Linux four-scan acceptance remain separate work.

## Remove SOCKS5H proxy support

- Uses the published ProcessKit v0.2.4 module and removes the local `../processkit` replacement. Explicit SOCKS5H inputs are rejected; HTTP, HTTPS, SOCKS5 and socks share links remain supported. Existing SOCKS5H configuration requires manual correction. System environment inheritance remains unchanged.
- Windows/amd64 verification passes: `go test ./...` (394 tests in 1 package), `go vet ./...`, and `go build ./...`. `go list -m` resolves ProcessKit v0.2.4 from the module cache without a replacement; race tests were not run.

## Unified ordered protocol discovery (2026-12-23)

- Explicit HTTPS cloning did not share TanSpec's probe-only scheme stripping/SSH retry. Added opt-in Config.DiscoverTransports and reused the existing credential plan executor for Probe and Clone, rather than enabling a competing implicit fallback policy.
- Configured identities retain host/default ordering and strict protocol scope. Only an unconfigured plan discovers local identities; input protocol is first, custom ports are not converted, and explicit HTTP does not introduce other protocols.
- CloneResult now retains safe Attempts. Candidates share the total deadline, preserve pinned commits and clone options, and use existing staging cleanup. Proxy/TLS/SSH trust failures are terminal.
- Targeted credential/ordering/clone/fallback tests passed (44.6% whole-package statement coverage for the selected subset); go vet passed. Full-suite and race execution were not requested.
- Paired TanSpec live acceptance used the original HTTPS URL with no configured credential and the user's id_rsa: HTTPS failed, SSH resolved and cloned commit 7b6803b82c7306176fc682b04615e170387d9d82; SSH-updated input used one SSH candidate. Temporary checkout/config directories were removed by test cleanup.
