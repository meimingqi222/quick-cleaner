# Agent Note: Antigravity 会话临时缓存清理必须排除活跃会话并绕开 SQLite 只读假活跃

Status: implemented

## Problem

Antigravity（Desktop / CLI / ACP / IDE）将 `scratch/`、`.tempmediaStorage/`、`browser_sandbox/screenshots/` 和 `browser_recordings/<id>/` 绑定到会话目录并随会话持久化。当 Agent 把 `DerivedData` 等构建缓存或大量浏览器截图写入其中时，会持续累积到数 GB；而现有 `.gemini` 规则只覆盖早期 Gemini CLI 布局。

直接把这些目录加入智能清理有三个非显然风险：

1. **误删正在使用中的会话临时文件**：活跃会话持有 `presence/<id>.lock` 排他锁，但并非每一毫秒都在 `scratch/` 内打开文件句柄，单靠 `SpotCheckInUse` 无法拦截；而且 Windows 上 `OpContents` 走 `leafOccupancyGate` 会跳过整目标 `SpotCheckInUse`。
2. **SQLite WAL 只读打开制造假活跃**：Antigravity 的会话数据库采用 WAL 模式，后台侧边栏索引只读打开数月前的旧会话时，也会刷新 `conversations/<id>.db-shm` 和 0 字节 `conversations/<id>.db-wal` 的 mtime；若把它们当成写入活跃证据，会导致大量闲置数月的缓存永远扫不到。
3. **误触会话本体与用户文件**：同目录下的 `conversations/`、`brain/<id>/*.md`、`.system_generated/`、`.user_uploaded/`、`browser_sandbox/downloads`、`cache/`（含插件市场与会话元数据）和 `antigravity-backup/` 不能作为临时缓存清理。

## Decision

- **在 `development` provider 内显式白名单四类临时叶子**：`internal/core/scan_antigravity.go` 仅扫描 `~/.gemini/{antigravity,antigravity-cli,antigravity-acp,antigravity-ide}` 下的非空 `brain/<id>/scratch`、`brain/<id>/.tempmediaStorage`、`brain/<id>/browser_sandbox/screenshots`（均为 `OpContents`，保留目录壳）与 `browser_recordings/<id>`（`OpTree`）；跳过符号链接与空目录，不把单一应用逻辑塞进通用规则选择器。
- **双信号活跃判定（进程锁 + 24 小时写入冷却）**：
  - `platform.IsFileLocked`（Unix `flock` / Windows 独占打开，不可读时 fail-closed）探测 `presence/<id>.lock`；
  - 冷却窗口检查 `presence/<id>.lock`、`conversations/<id>.db`、`.pb`、`brain/<id>`、`.system_generated/logs/transcript*.jsonl` 及目标目录前两层子项的 mtime；
  - 忽略 `conversations/<id>.db-shm`，对 `conversations/<id>.db-wal` 仅在 `Size() > 0` 时视为真实写入活动。
- **扫描与清理双端守门**：扫描时直接跳过活跃/冷却期内的会话；`CleanTargets` 在 `IsManagedAgentWorktree` 同级显式复核 `IsActiveAntigravityTemp`（命中以 `FailInUse` 拒绝，同时覆盖 macOS 与 Windows 的 `leafOccupancyGate` 路径），`DetectInUse` 同步标出「正在使用」。

## Alternatives considered

- 在 `rules/development.toml` 里新增通用嵌套通配符与锁/WAL 选择器：违背“规则是声明，单应用专用逻辑留在 provider”的原则，拒绝。
- 只依赖 `CleanTargets` 现有的 `SpotCheckInUse` 保护活跃会话：活跃会话未必在清理瞬间持有 `scratch/` 文件句柄，且 Windows `OpContents` 跳过整目标探测，拒绝。
- 把 `conversations/<id>.db-shm` 与所有 `.db-wal` 都当作活跃写入证据：实测被 SQLite 只读索引把数月前的闲置会话全部误判成活跃，拒绝。

## Consequences

- 智能清理可安全回收闲置 Antigravity 会话的构建缓存、临时媒体与浏览器截图/录屏，不会破坏任何会话记录或 Artifact。
- 刚结束不足 24 小时的会话临时目录本轮不会展示，等待冷却期满后再纳入清理；这是防止打断用户 `agy --resume` 的有意延迟。
- `browser_sandbox/downloads`、`outputs`、`cache/` 与 `antigravity-backup/` 不会被自动清理。

## Verification

- `internal/core/scan_antigravity_test.go::TestAntigravityTempTargetsSkipActiveAndRecentConversations`
- `internal/core/scan_antigravity_test.go::TestCleanTargetsRefusesAntigravityTempActivatedAfterScan`
- `internal/platform/file_lock_unix_test.go::TestIsFileLockedDetectsLiveFlock`
