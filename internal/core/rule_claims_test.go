package core

import (
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDeclarationClaimsKeepProviderSiblingsVisible(t *testing.T) {
	home := t.TempDir()
	rule := rules.RuleDefinition{ID: "fixture", Platform: "macos",
		Entries:  []rules.PathRule{{Root: "home", Path: "Claimed/Dir"}, {Root: "home", Path: "{variable}/templated"}, {Root: "home", Path: "Deep/A/B/C"}},
		Catalogs: map[string][]rules.Layout{"roots": {{Path: "Browser"}}, "agents": {{Path: "Agent", Children: []rules.LayoutChild{{Path: "Cache"}, {Path: "Logs"}}}}},
		Directories: []rules.DirectoryRule{
			{Root: "home", Paths: []string{"{roots}"}, Select: rules.Selection{Kind: "signature_leaves"}},
			{Root: "home", Paths: []string{"{agents}"}, Select: rules.Selection{Kind: "layout_children", Catalog: "agents"}},
			{Root: "home", Paths: []string{"Workspaces"}, Select: rules.Selection{Kind: "linked_worktrees"}},
			{Root: "home", Paths: []string{"Unclaimed"}, Select: rules.Selection{Kind: "children"}},
		},
	}
	s := &rules.RuleSnapshot{Bundle: rules.RuleBundle{Rules: []rules.RuleDefinition{rule}}}
	c := CollectRuleClaims(s, map[string]string{"home": home}, "macos")
	for _, name := range []string{"Claimed", "Agent", "Workspaces", "Unclaimed", "Deep", "{variable}"} {
		if c.Owns(home, name) {
			t.Fatalf("provider root incorrectly hidden: %s", name)
		}
	}
	if !c.Owns(home, "Browser") || !c.Owns(filepath.Join(home, "Claimed"), "Dir") || !c.Owns(filepath.Join(home, "Agent"), "Cache") {
		t.Fatal("emitting declarations were not claimed")
	}
	if got := c.ClaimedChildren(home, "Agent"); !reflect.DeepEqual(got, []string{"Cache", "Logs"}) {
		t.Fatalf("direct children: %v", got)
	}
	if got := c.ClaimedChildren(home, "Deep"); len(got) != 0 {
		t.Fatalf("deep claim became shallow: %v", got)
	}
	if got := c.ClaimedChildren(filepath.Join(home, "Deep", "A"), "B"); !reflect.DeepEqual(got, []string{"C"}) {
		t.Fatalf("deep direct claim lost: %v", got)
	}
	for _, unavailable := range []RuleClaims{CollectRuleClaims(s, map[string]string{"home": home}, "windows"), CollectRuleClaims(s, nil, "macos")} {
		if unavailable.Owns(home, "Browser") || len(unavailable.ClaimedChildren(home, "Agent")) != 0 {
			t.Fatal("other platform or unavailable root claimed paths")
		}
	}
}
