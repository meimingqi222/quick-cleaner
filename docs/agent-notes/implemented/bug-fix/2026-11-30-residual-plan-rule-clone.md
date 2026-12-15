# Agent Note: 残留清理计划构造不得逐项深拷贝规则包——EngineRuleRef 只能作为无规则项的回退

Status: implemented

## Problem

用户反馈残留永久删除「逐条蠕动」：1267 项清理在 UI 上以肉眼可见的速度逐项推进。逐层实测排除了所有直觉嫌疑：注册表值完整原生管线（验证+删除+再验证）0.1ms/项，适配器单次操作 0.014ms，`plan.Validate()` 几乎免费（0.000ms）。但纯内存 fake native 的端到端管线仍然 1.24ms/项——开销在 Go 机械层。pprof 显示热点是 `encoding/json`：`windowsResidualCleanPlan` 里 `rule := EngineRuleRef()` 无条件执行后再被 `item.Rule` 覆盖，而 `NewRuleRef` 对未捕获快照会 `clonePlanValue`（json.Marshal+Unmarshal 整个规则包）。每项白付一次全包深拷贝（3489 次分配），1261 个注册表项累计约 2 秒纯浪费，且随规则包增长而恶化。

## Decision

`windowsResidualCleanPlan` 改为惰性分支：item 自带 Rule（生产扫描总会附加，见 `apps_residual_windows_policy.go` 的 `items[n].Rule = &rule`）时直接用，`EngineRuleRef()` 只在无规则项的兜底分支执行。语义完全不变——两种路径产生的 plan rule 本来就立即被 `*item.Rule` 覆盖。

之所以用分配数而不是耗时做回归断言：未覆盖的浪费在行为上完全不可见（覆盖后结果相同），计时测试在 CI 上不稳定；分配计数是确定值，深拷贝（3489 次）与直接引用（8 次）差 400 倍以上，阈值 100 宽松且不可能抖动过线。

## Alternatives considered

- 同键注册表值批处理 + 逐项并行化（原优化计划）：根因修复后串行管线机械成本降到 5.7µs/项，1261 项总开销从秒级降到百毫秒级，批处理/并行化收益趋近于零而语义风险真实（并行破坏逐项顺序语义、批处理绕过逐项 executeCapability 审计），故放弃。
- 给 `NewRuleRef` 加快照缓存：改变规则快照生命周期的全局语义，影响面远超本次修复；惰性构造以零语义代价解决热点。
- 用 pprof 时间阈值做回归断言：CI 抖动会制造 flaky，分配计数确定性强。

## Consequences

残留清理逐项成本从 ~1.4ms 降到 ~6µs（机械层）。用户可感效果：1261 项注册表残留从「逐条蠕动两分钟」变为秒级完成。`apps_residuals.go` 的 `CleanupPlan()` 与 `cleaner_targets.go` 冲突分支存在同款先构造后覆盖写法，但它们每次扫描/冲突只执行一次，不在逐项热路径上，未动；同类写法新增时应引以为戒（P147）。

## Verification

- `internal/residuals/apps_residual_clean_windows_policy_test.go::TestWindowsResidualCleanPlanReusesItemRuleWithoutClone`（分配数阈值断言）

Proved: 制造型红跑——仅撤惰性分支恢复无条件 `EngineRuleRef()`，focused 测试红成 `plan construction deep-cloned the rule bundle: 3489 allocations, want <= 100`，证据存于 `docs/agent-notes-evidence/2026-11-30-residual-plan-rule-clone-red.log`；恢复后同 focused 转绿。基准对比（同一 benchmark、生产形态 item 带 Rule）：修复前 144ms/100 项，修复后 0.57ms/100 项，约 250 倍。
