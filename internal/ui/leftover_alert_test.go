package ui

import (
	"fmt"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestLeftoverAlertStrings(t *testing.T) {
	zh := leftoverAlertStrings(Chinese)
	if zh.title != "卸载残留检测" {
		t.Fatalf("unexpected zh title: %q", zh.title)
	}
	if zh.selectAll != "全选" || zh.selectSafe != "仅选常规" {
		t.Fatalf("unexpected zh selection labels: %q, %q", zh.selectAll, zh.selectSafe)
	}
	if zh.certain == "清除" {
		t.Fatalf("certain category should not be named with bare action verb '清除'")
	}
	if zh.unverified != "待核对归属" || zh.appData != "应用数据、容器与服务" || zh.pickBadge != "手动勾选" {
		t.Fatalf("unexpected zh group labels: %q, %q, %q", zh.unverified, zh.appData, zh.pickBadge)
	}
	if zh.authTip != "清理标记“需系统授权”的项目时会触发一次 Touch ID / 密码确认" {
		t.Fatalf("unexpected zh auth tip: %q", zh.authTip)
	}

	en := leftoverAlertStrings(English)
	if en.title != "Leftover Detection" {
		t.Fatalf("unexpected en title: %q", en.title)
	}
	if en.selectAll != "Select all" || en.selectSafe != "Safe only" {
		t.Fatalf("unexpected en selection labels: %q, %q", en.selectAll, en.selectSafe)
	}
	if en.unverified != "Ownership Unverified" || en.appData != "App Data, Containers & Services" || en.pickBadge != "Select manually" {
		t.Fatalf("unexpected en group labels: %q, %q, %q", en.unverified, en.appData, en.pickBadge)
	}
}

// 「归属仅靠名称匹配」（Possible → Review）与「删除需要系统授权」（Auth）是
// 两个独立维度：分组只看 Confirm/Review，Auth 只影响行内徽标和授权提示。
func TestLeftoverGroupsSeparateOwnershipFromAuthorization(t *testing.T) {
	entries := []TrayLeftoverItem{
		{Name: "routine"}, // 0: 常规 → certain
		{Name: "possible", Confirm: true, Review: true},                // 1: 归属未核实 → review
		{Name: "confirmed-data", Confirm: true},                        // 2: 归属确定但需手动 → data
		{Name: "manual", Manual: true, Confirm: true, Review: true},    // 3: 手动项不分组
		{Name: "auth-review", Confirm: true, Review: true, Auth: true}, // 4: Auth 不影响分组
		{Name: "auth-certain", Auth: true},                             // 5: Auth 不影响分组
	}
	certain, review, data := leftoverGroups(entries)
	if !slices.Equal(certain, []int{0, 5}) {
		t.Fatalf("certain=%v", certain)
	}
	if !slices.Equal(review, []int{1, 4}) {
		t.Fatalf("review=%v", review)
	}
	if !slices.Equal(data, []int{2}) {
		t.Fatalf("data=%v", data)
	}
}

func TestLeftoverAlertSVGPreparsed(t *testing.T) {
	if alertTrashSVG == nil {
		t.Fatal("alertTrashSVG must be non-nil")
	}
	if alertCloseSVG == nil {
		t.Fatal("alertCloseSVG must be non-nil")
	}
	if alertBroomSVG == nil {
		t.Fatal("alertBroomSVG must be non-nil")
	}
	if alertLockSVG == nil {
		t.Fatal("alertLockSVG must be non-nil")
	}
	if alertInfoSVG == nil {
		t.Fatal("alertInfoSVG must be non-nil")
	}
	if alertRightSVG == nil {
		t.Fatal("alertRightSVG must be non-nil")
	}
}

func TestLeftoverAlertReportsObservedStatusAndAuthorization(t *testing.T) {
	for _, language := range []Language{Chinese, English} {
		for _, tc := range []struct {
			name                  string
			orphan, inTrash, auth bool
		}{
			{name: "orphan", orphan: true},
			{name: "removed"},
			{name: "trashed", inTrash: true},
			{name: "authorization", orphan: true, auth: true},
		} {
			t.Run(fmt.Sprintf("%d/%s", language, tc.name), func(t *testing.T) {
				s := LeftoverAlert{Language: language}
				entry := TrayLeftover{Name: "Example", Items: 1, Size: "2.6 MB", Orphan: tc.orphan, InTrash: tc.inTrash,
					Entries: []TrayLeftoverItem{{Name: "cache", Confirm: true, Review: true, Auth: tc.auth, Selected: true}}}
				copy := leftoverAlertStrings(language)
				tt := ui.NewTester(func(c *ui.Context) { s.renderApp(c, LeftoverAlertActions{}, copy, 0, entry) }, 800, 800)
				if tt.HasText(copy.inTrash) != tc.inTrash {
					t.Fatalf("trash status has no matching observation: %v", tt.Texts())
				}
				status, summary := copy.removed, copy.summary
				if tc.orphan {
					status, summary = copy.candidates, copy.candidateSummary
				} else if tc.inTrash {
					status = copy.inTrash
				}
				if !tt.HasText(status) || !tt.HasText(fmt.Sprintf(summary, entry.Items, entry.Size)) {
					t.Fatalf("wrong status or summary: %v", tt.Texts())
				}
				if !tt.HasText(copy.unverified) || tt.HasText(copy.authBadge) != tc.auth || tt.HasText(copy.authTip) != tc.auth {
					t.Fatalf("ownership and authorization conflated: %v", tt.Texts())
				}
			})
		}
	}
}
