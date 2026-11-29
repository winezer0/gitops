# 实施记录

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
