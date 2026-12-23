# GitOps

## Ordered protocol discovery

Set `Config.DiscoverTransports: true` to make `Probe` and `Clone` execute the same ordered access plan, including explicit HTTPS and SSH URLs. Configured host credentials precede defaults; within each scope the input protocol comes first. With `StrictCredentialScopes`, a host identity shadows the default for the same protocol. Configured failures never fall through to local identities.

When no scoped identity applies, the input protocol is tried first, followed by HTTPS/SSH (or the protocols supplied by `ProbeTransportsFor`). Explicit HTTP stays HTTP. Cross-protocol custom ports are not guessed. Success stops the plan; all candidates share the request timeout. Authentication/repository-access errors permit another candidate; network errors permit another unconfigured candidate. Proxy configuration, certificate validation, SSH trust, ref, filesystem, cancellation and total-timeout errors stop execution. Nested implicit transport fallback is disabled inside this plan.

Both result types expose `Attempts`; failures retain safe summaries and original causes. Clone candidates retain ref/commit and limits, and reuse the existing isolated staging/cleanup lifecycle. Leave `DiscoverTransports` unset to retain the earlier concurrent shorthand discovery behavior.


配置 `Config.ProbeTransportsFor` 可为无协议地址启用并发协议探测：回调返回允许的协议（HTTP 必须显式加入），每个候选通过 `CredentialForRepository` 获取独立凭证。首个成功读取指定引用的候选立即返回并取消其余探测，不等待其超时或清理；所有候选共用请求超时，并受全局 32、每主机 4 的连接限制。`ProbeResult.Attempts` 返回各协议状态，`Repository.URL` 返回实际成功地址；`Clone` 使用相同逻辑和选定地址。克隆前探测由 `Config.ProbeTimeout` 限制，默认 15 秒。未配置此回调时保留下面的默认行为。

无协议仓库地址默认使用 HTTPS。`Client.Probe` 和 `Client.Clone` 可从 `Credential.HTTPTransport` 读取主机的 HTTP/HTTPS 偏好；显式地址协议始终优先。该偏好也用于默认凭证 API；满足原有条件的 SSH 回退固定使用 HTTPS，显式 `APIURL` 保持自身协议。未配置偏好时继续使用 HTTPS。

HTTP(S) 仓库读取引用失败且地址未带 `.git` 时，会验证一次追加 `.git` 的地址。探测结果通过 `ProbeResult.Repository.URL` 返回实际成功的地址，克隆使用同一候选地址。认证、主机校验和超时错误不触发此重试。

[English](README.en.md)

SSH URL 和 SCP 风格地址在远端明确报告仓库不可用时，也会补 `.git` 重试一次，适用于直接访问、协议探测和跨协议回退。重试保留用户名、主机、端口及路径形式；认证、主机密钥、网络、超时和本地文件错误不会触发此重试。

GitOps 是一个 Go 工具包，用于在应用内受控地探测、克隆和校验 HTTP、HTTPS、SSH Git 仓库。它提供远程引用解析、限额克隆、工作区校验和凭证检查；凭证存储及主机/DNS 安全策略由调用方提供。

## 功能

GitOps 提供以下操作：

- `ParseURL`：解析并校验仓库地址。
- `Client.Probe`：探测仓库并解析分支、标签和提交引用。
- `Client.Clone`：克隆仓库，可指定引用、浅克隆深度、稀疏路径和递归子模块策略。
- `Client.Checkout`：切换到指定分支、标签或提交。
- `Client.ValidateCheckout`：校验本地工作区的远程地址、提交和干净状态。
- `Client.Probe`：检查凭证是否具有指定仓库的读取权限。
- `Client.TestHostCredential`：HTTPS 支持 GitHub、GitLab、Gitea 和自定义 HTTPS 用户 API；SSH 通过严格校验主机密钥的握手检查密钥。

`Probe` 检查凭证是否能访问指定仓库。`TestHostCredential` 不依赖仓库路径：Token 凭证通过相应服务商的用户 API 验证（默认 HTTPS，显式 `APIURL` 可用 HTTP）；SSH 凭证通过启用严格主机密钥校验的 Go SSH 握手验证。结果分别提供 `CredentialStatus` 和 `ProfileAccess`，区分令牌是否被接受与用户资料是否可读。主机凭证检查未通过时，方法会同时返回结果和 `*CredentialTestError`；通过 `Diagnostic.Code` 查看具体原因。用户资料 API 验证不代表凭证有权访问某个私有仓库；如需确认仓库权限，请使用 `Probe`。

调用方应同时检查结果和错误。比如资料 API 返回权限范围不足时，`CredentialStatus` 仍可能是 `accepted`，而 `ProfileAccess` 为 `insufficient_scope`：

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

示例中的 `ctx`、`client` 和 `request` 由调用方提供；需导入 `errors`、`log` 和 `github.com/winezer0/gitops`。

服务商 API 请求不会跟随重定向，避免将令牌转发到重定向目标。自定义 API 地址必须使用 HTTPS，且不能包含用户信息、查询参数或片段。

## 快速开始

以下片段假定写在返回 `error` 的调用方函数中；`ctx`、`repositoryURL`、`credentials` 和 `ssrfPolicy` 由应用提供。示例使用仓库级凭证回调，并假设已导入 `fmt` 和 `github.com/winezer0/gitops`。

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

## 凭证和安全

`Probe` 和 `Clone` 由 GitOps 统一按以下顺序选择凭证：

1. 请求显式传入的 `Credential` 优先于配置和本地 SSH 发现。
2. `Config.CredentialsByHost` 优先于 `Config.DefaultCredentials`；精确的主机和端口配置优先于仅主机名配置。每个范围内先尝试 URL 对应协议，再尝试已配置的 HTTPS、SSH；无协议地址还可使用显式配置的 HTTP 凭证。同协议的相同凭证只尝试一次。设置 `StrictCredentialScopes: true` 后，每种协议仅选择最具体的配置范围，失败后不会在同一协议重试更宽范围；默认保留按范围依次重试的行为。两种模式均不会在配置凭证失败后回退本地发现。
3. 仅在没有适用的主机或默认凭证时，才使用 `CredentialForRepository`，随后才允许已启用的本地 SSH 发现（`DiscoverSSHKeys`）或匿名访问。已有配置凭证时不读取本地 SSH 配置和私钥；配置凭证尝试失败也不会回退到本地 SSH。

配置尝试共用一次请求超时。认证、缺少凭证、远端仓库不存在错误可继续下一项配置；网络、TLS、本地文件、引用、取消、超时和主机密钥错误立即停止。切换协议保留仓库路径，自定义端口必须提供对应协议的明确 URL；显式 HTTPS/SSH 地址不会降级到 HTTP。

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
    DiscoverSSHKeys: true, // 仅在没有适用配置凭证时使用。
})
```

`PlanCredentials` 返回有序的 URL、协议、来源和凭证，不读取本地 SSH 文件；返回值含敏感信息，不应直接记录。`OnEvent` 提供凭证尝试、失败和成功事件，`ProbeResult.Attempts` 包含已尝试的配置路径。递归子模块按自己的主机选择凭证，并受整个工作区的超时约束。TanSpec 仅传入配置并消费结果，不再维护另一套选择规则。

主机凭证测试通过 `CredentialTestRequest.Credential` 显式传入凭证。仓库回调应只返回对应仓库范围的凭证。HTTP 和 HTTPS 仓库使用用户名和 Token/密码；SSH 凭证可使用私钥字节或私钥文件路径，并可提供解密口令。

Go 引擎默认验证 HTTPS 证书，并要求显式配置 SSH 主机密钥信任来源，例如 `known_hosts` 文件或应用回调。本机 SSH 配置和密钥发现通过 `DiscoverSSHKeys` 显式启用。不要将密钥或令牌放进仓库 URL。

应用可设置 `SSHTrustOnFirstUseFile` 为持久化 `known_hosts` 路径，自动记录首次遇到的主机密钥。后续连接会重新读取该文件并拒绝已记录主机的密钥变化；记录失败时连接也会失败。不设置时仍使用原有严格校验。服务部署时应让该文件所在目录持久化，并限制其他用户的写入权限。

需要在 HTTP(S) 与 SSH 认证失败后尝试备用传输时，可启用 `FallbackGitTransportOnAuthFailure`。GitOps 先尝试原地址；符合回退条件时，HTTP(S) 可尝试 SSH，SSH 可尝试 HTTPS。原 HTTP(S) 端口不会沿用到 SSH。网络、TLS、仓库不存在或引用错误不会触发回退；HTTPS 不会自动降级到 HTTP。HTTP 地址必须显式填写 `http://`，无协议地址由集成方决定如何补全。HTTP 会明文传输仓库内容和配置的凭证，请只用于可信网络中的仓库。

????/???????????????????????????? HTTP(S) ?????????? SSH ??????? HTTP ???

`AllowedHosts` 中只写主机名时，允许该主机使用自定义端口；写入主机名和端口时，只允许该端口。服务端应用应同时配置 `AllowedHosts` 和 `ValidateHost`，以便在访问仓库、服务商 API 和子模块前应用 DNS 与 SSRF 安全策略。

不支持系统凭证助手。集成方应通过请求或 `CredentialForRepository` 加载凭证。

## 克隆行为

网络探测、克隆、凭证检查和引用切换使用调用方的 `context.Context`，并遵守请求或客户端超时。本地 `ValidateCheckout` 是同步检查，不接收 context。默认浅克隆深度为 1，默认工作区大小上限为 5 GiB（`MaxCloneBytes`）。克隆目标目录必须不存在，除非设置 `ReplaceExisting`。`ReusePinned` 只会复用与指定固定提交匹配且状态干净的工作区。`DestinationRoot` 可将克隆路径限制在指定目录内。结果会标明实际执行引擎。

`SparsePaths` 指定相对于仓库根目录的目录，例如 `[]string{"cmd", "internal/source"}`。Go 引擎只会在工作区物化选中的目录；当前 go-git 传输仍可能下载其他路径对应的仓库对象。路径列表为空时检出完整仓库。

递归子模块默认关闭。设置 `CloneRequest.RecurseSubmodules` 后，GitOps 会按父仓库记录的 gitlink 提交克隆子模块，不会推进子模块分支。根仓库的浅克隆深度会传递给所有子模块。相对 URL 根据父仓库地址解析；解析出的每个子模块地址都会接受与根仓库相同的主机、SSRF 和凭证校验。总超时和克隆大小限制覆盖整个工作区；递归超过 32 层时会返回资源限制错误。`Probe` 只检查根仓库和指定引用，子模块权限在递归克隆时检查。

固定提交会在请求的浅克隆深度内获取。若该深度内没有目标提交，克隆返回 `ErrCommitUnavailableAtDepth`，不会静默下载完整历史。

## 传输支持

| 协议 | 引擎 | 凭证 | 服务端校验 |
| --- | --- | --- | --- |
| HTTPS | go-git | 用户名和 Token/密码 | 默认验证 TLS 证书 |
| SSH | 进程内 Go SSH | 私钥字节或路径，可选口令 | 严格验证 `known_hosts` 或应用回调 |

Git 仓库操作由 go-git 和进程内 Go SSH 执行；不调用 system Git、OpenSSH 或 ProcessKit 的进程执行能力。认证、主机校验、引用解析、网络、超时和取消错误会直接返回，不会通过其他引擎重试，避免掩盖凭证、主机校验或仓库权限问题。

### 出站代理支持

`Config.ProxyFor` 为 HTTP(S) Git 操作及服务商凭证 API 请求提供代理策略。未设置回调时使用进程的 HTTP 代理环境变量；设置回调后，返回的策略必须是已解析的 `system`、`custom` 或 `direct`。`inherit` 必须由调用方先解析。

| 模式 | 行为 |
| --- | --- |
| `system` | 使用 Go HTTP 代理环境变量，并遵守 `NO_PROXY`。 |
| `custom` | 使用策略中的代理 URL。 |
| `direct` | 直连，不使用代理。 |

代理 URL 支持 `http://`、`https://`、`socks5://`。ProcessKit 的 `processkit/proxy` 负责校验和规范化，并支持 SOCKS 分享链接，例如 `socks://dXNlcjpwYXNz@proxy.example:1080#work` 会规范化为 `socks5://user:pass@proxy.example:1080`。支持 Base64 编码的 `username:password` 凭据及可选的 `#标签`；标签会被移除。GitOps 使用 Go HTTP 传输应用规范化后的代理 URL。`socks5h://` 不再支持。

Git 的 SSH 传输由进程内 Go SSH 支持，但不经过 `Config.ProxyFor`，目前只支持直连；SSH 代理、ProxyJump 和 ProxyCommand 不受支持。GitOps 不解析 `ss://`、`vmess://`、`vless://`、`trojan://` 或 Clash YAML 等通用代理订阅格式。

## 进度、诊断和任务日志

`ProbeRequest`、`CloneRequest` 和 `CredentialTestRequest` 可通过 `OnEvent` 接收结构化进度和安全诊断事件。`CloneRequest.OnProgress` 还会提供引擎、阶段、百分比、已接收/总对象数和接收字节数。任务日志的持久化和面向用户的格式由调用方负责。

接收 pack 数据与最终索引心跳共用 `Config.CloneProgressInterval`，默认 3 秒，不接受负值。最终字节数和阶段切换立即上报。`BytesPerSecond` 表示平均数据速度，`Elapsed` 表示传输和索引耗时。远端压缩消息的频率保持原样，不推算整体百分比或剩余时间。

错误消息和 `Diagnostic` 不包含原始进程输出或凭证。服务商 API 路由与认证检查由 GitOps 实现；凭证的保存和查找由调用方负责。`ErrorCode` 返回稳定且经过脱敏的错误分类。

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

## 本地验证

```sh
go test ./...
go vet ./...
```

默认测试套件无需访问外部仓库或凭证，覆盖服务商 API 路由与重定向拒绝、请求/仓库/旧式凭证优先级、HTTPS 与 SSH 操作、拒绝未知 SSH 主机密钥、分支/标签/提交解析、稀疏工作区检出，以及失败后的克隆目录清理。GitHub Actions 会使用 `go.mod` 声明的 Go 版本，在 Windows 和 Linux 上运行 `go test ./...` 与 `go vet ./...`。

## 可选的外部兼容性测试

可通过以下环境变量提供测试仓库：`GITOPS_TEST_GITHUB_URL`、`GITOPS_TEST_GITLAB_URL`、`GITOPS_TEST_GITEA_URL`、`GITOPS_TEST_GITEE_URL` 或 `GITOPS_TEST_PRIVATE_URL`。每个变量可配套 `_REF`、`_USERNAME`、`_TOKEN`、`_PASSWORD` 和 `_SSH_KEY_FILE`。私有凭证应通过获批的密钥存储或 CI 密钥注入提供；测试只报告脱敏后的错误类别。默认测试会探测并克隆仓库、比较解析出的提交；每个用例的超时为 45 秒。未配置仓库时会跳过。

私有仓库还可启用额外用例：`GITOPS_TEST_PRIVATE_REF_MATRIX=1` 测试默认引用、分支、标签和提交；`GITOPS_TEST_PRIVATE_NEGATIVE=1` 测试缺失/错误凭证和引用等失败路径；`GITOPS_TEST_PRIVATE_USER_API=1` 测试 GitLab 用户资料 API，并在该用例中跳过仓库探测和克隆。引用矩阵的超时为 2 分钟。

SSH 测试可将 `GITOPS_TEST_PRIVATE_URL` 设为 SSH 克隆地址，例如 `git@git.example.org:team/repo.git`，并提供私钥文件。`GITOPS_TEST_SSH_DISCOVERY=1` 可启用本机 SSH 密钥发现，`GITOPS_TEST_SSH_USER_KNOWN_HOSTS=1` 可启用用户 `known_hosts`。默认严格拒绝未知主机密钥；应用显式启用首次信任后会记录未知密钥，已记录密钥变化仍会被拒绝。

## 本地仓库分析

本地操作与远程操作使用同一个 `Client`，不需要系统 Git，不暴露 go-git 类型：

- `InspectRepository(ctx, LocalRequest)`：从根目录或子目录读取仓库根目录、HEAD、分支、裸仓库及空仓库状态，支持 linked worktree。
- `ResolveCommit(ctx, ResolveCommitRequest)`：解析本地分支、标签或提交表达式，返回提交及有序父提交；空 Ref 表示 HEAD。
- `ChangedFiles(ctx, ChangedFilesRequest)`：返回稳定排序、使用 `/` 的仓库相对路径及变更类型。

比较必须显式选择 `Mode`：`ChangeBetweenCommits` 使用 From/To；`ChangeSingleCommit` 使用 Commit，与首父提交比较，根提交与空树比较；`ChangeWorkingTree` 不接受引用参数，合并暂存、未暂存和未跟踪文件，遵守仓库忽略规则。

重命名复用引擎相似度检测，提供 OldPath 和 Path；删除只有 OldPath，新增和未跟踪只有 Path；修改同时保留相同的 OldPath 和 Path。删除后重建的文件按修改返回。

这些接口只读，不联网、不 fetch、不修改 HEAD、索引或工作区。浅克隆缺失父对象时返回错误，不当作根提交。Timeout 与现有请求一致，通过 OperationError 保留取消、超时、非法引用和仓库不存在的分类。底层不可中断的调用会在返回后检查 context。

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
