# Agent Note: 残留复核弹窗的列表必须可压缩

Status: implemented

## Problem

macOS 残留复核弹窗在同时出现占用横幅、常驻删除说明和较长残留列表时，底部「推荐选中 / 全选 / 清空选择 / 取消 / 彻底清除」动作行会越过弹窗圆角底边。截图中的 Visual Studio Code 复核只有 12 项残留，但 launchd 与进程证据换行后占用了大量高度；列表被 `Height(...).Shrink(0)` 固定为最高 280 DIP，外层 `MaxHeight(530)` 只能限制弹窗内容盒，不能阻止不可压缩子元素继续向下排版并把动作行推出面板。

## Decision

残留列表保留按数量计算的最高 280 DIP 视口和虚拟化行构建，但不再声明 `Shrink(0)`。mygo 的 flex 默认允许子元素压缩；当标题、占用横幅、系统扩展提示或常驻说明占用更多高度时，列表视口先让出高度，动作行始终留在对话框内。列表仍是滚动容器，项数较多时只构建视口内行，不恢复逐行全量构建。

## Alternatives considered

- 缩短 occupancy 文案或截断更多行：只能缓解这一种来源，系统扩展提示、 localized 文本换行或更小窗口仍会溢出。
- 给整个弹窗内容加滚动：用户必须先滚到底部才能看到主操作，且动作行不再固定可见。
- 改小固定列表高度：仍是硬编码补偿，无法随横幅实际高度变化。

## Consequences

无横幅或少量残留时列表仍按原规则展开到最高 280 DIP；横幅较高时列表变矮并滚动，操作按钮保持可见。极端内容仍受文本自身最小高度约束，但不再由列表固定高度主动把动作行挤出弹窗。

## Verification

- `internal/ui/apps_page_test.go::TestResidualReviewKeepsActionsInsideDialog`

Proved: natural red (TDD) — before removing `Shrink(0)`, the focused test failed with the clean action bottom at 701 versus dialog bottom 685, recorded in `docs/agent-notes-evidence/residual-dialog-overflow-red.log`. After the layout fix the same focused test passed, recorded in `docs/agent-notes-evidence/residual-dialog-overflow-green.log`.
