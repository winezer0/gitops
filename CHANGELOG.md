# 更新日志

## [0.1.2] - 2026-12-17

- 修复 Git 发布 pack 文件时，临时文件并发改名导致克隆过程中的工作区大小扫描误报失败的问题。
- 实时扫描仅忽略已消失的子项；发布工作区前仍执行严格的完整大小检查，避免超限数据漏检。
- 增加 pack 改名并发及发布前验证的回归测试；无公开 API 或配置变更。
- 验证：`go test ./...`、`go vet ./...`。

## [0.0.12] - 2026-12-15

- 修复无 .git 地址重试失败时丢失最终认证错误的问题，使探测和克隆继续按实际错误执行认证回退。
- SSH 认证失败后的备用协议固定为 HTTPS，不再读取 HTTP 协议偏好；HTTP(S) 地址和默认用户 API 仍使用原有协议配置。
- **行为变更**：MaxReferences 从所有引用合计上限改为每类引用上限；旧配置的 SSH 到 HTTP 回退改为 HTTPS。

- `ProbeRequest.MaxReferences` 按引用类别限制返回数量，避免 GitLab 等服务的其他引用挤掉分支或标签；认证诊断补充 HTTP 状态码。
- 主机凭证成功诊断明确说明它验证的是服务商用户 API；HTTP(S) 认证失败并由 SSH 回退成功时，建议检查实际仓库读取权限。

## [0.0.11] - 2026-12-15

- 无协议仓库地址可按凭证的 `HTTPTransport` 选择 HTTP 或 HTTPS；空值继续使用 HTTPS，显式地址不改写。
- 默认认证 API 与 SSH 回退使用相同的协议偏好；显式认证 API 地址优先。
- HTTP(S) 引用读取失败且地址没有 `.git` 时验证一次后缀地址，探测与克隆使用成功的地址，并返回实际请求的认证 API 地址。

## [0.0.10] - 2026-12-15

- 支持显式 `http://` Git 仓库的探测、克隆及配置凭证，复用现有 HTTP(S) 传输和主机重定向校验；禁止 HTTPS 自动降级到 HTTP。
- **破坏性变更**：将 `Config.FallbackSSHOnHTTPSAuthFailure` 更名为 `FallbackGitTransportOnAuthFailure`，使 HTTP 与 HTTPS 认证失败后的 SSH 回退使用同一配置。
- HTTP 会明文传输仓库内容及配置的凭证；自定义凭证 API 地址可显式使用 HTTP，默认 API 仍为 HTTPS。无协议地址的默认协议由集成方决定。

## [0.0.9] - 2026-12-15

- 新增可选的 SSH 首次连接信任：设置 `Config.SSHTrustOnFirstUseFile` 后，将未知主机密钥写入指定的持久化 `known_hosts` 文件；后续连接正常校验，密钥变化或写入失败时拒绝连接。未设置时继续严格校验。
- 首次信任通过请求事件报告；未知密钥、密钥变化和信任文件写入失败提供结构化诊断。
- **破坏性变更**：移除旧的 `Config.CredentialFor`、`Config.UseCredentialHelpers`、`ErrCredentialHelpersUnsupported`、`Client.TestCredential`、`EventProcess` 和 `ProcessSnapshot`。仓库凭证改用 `CredentialForRepository` 或请求级 `Credential`；仓库访问验证改用 `Probe`，主机凭证验证继续使用 `TestHostCredential` 并显式传入凭证。
- 更新中英文 README、设计文档、调用方和相关测试。

## [0.0.8] - 2026-12-13

- 优化 go-git 检出时的文件写入流程，提高检出性能，并补充文件系统行为测试。

## [0.0.7] - 2026-12-12

- 增加 Git 认证失败时 HTTPS 与 SSH 之间的双向传输回退。
- 修复回退过程中显式传入的凭证未被保留的问题。

## [0.0.6] - 2026-12-01

- 克隆暂存目录清理失败时，同时保留原始操作错误和清理错误；Windows 文件占用采用有次数上限、独立于调用取消状态的重试。
- 备份目录清理采用相同重试策略，并覆盖备份后取消、恢复失败和保留恢复副本等情况。

## [0.0.5] - 2026-11-30

- 对 Windows 目录发布时的短暂文件占用进行有限、可取消的重试；取消后仍执行必要的回滚。
- 将本地文件系统错误与网络错误分别分类，同时保留原始错误原因并对公开诊断脱敏。
- 增加只读本地仓库检查、提交解析和结构化文件差异，复用现有 go-git 引擎及仓库发现逻辑。
- 覆盖暂存重命名、重建已删除文件、初始及合并提交、关联工作区和取消操作；隔离非仓库测试夹具，避免受父级 Git 仓库影响。

## [0.0.4] - 2026-11-24

- 支持 HTTPS 目标在符合回退条件时尝试 SSH 认证。

## [0.0.3] - 2026-11-20

- 修复 Windows SSH 用户目录路径别名处理，并补充 SSH 身份文件路径比较测试。
- 明确中英文 README 中的能力说明。

## [0.0.2] - 2026-11-20

### 破坏性变更

- 将 `CredentialTestResult.Authenticated` 替换为 `CredentialStatus` 和 `ProfileAccess`。
- `Client.TestHostCredential` 检查失败时同时返回诊断结果和 `*CredentialTestError`；调用方应使用 `errors.As` 并检查 `Diagnostic.Code`。
- 用户资料 API 权限不足时，结果可表示凭证已被接受且 `ProfileAccessInsufficientScope`，但仍返回类型化错误；该结果不证明具备仓库访问权限。
