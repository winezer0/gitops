# 实施记录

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
