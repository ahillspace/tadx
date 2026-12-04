package agenttarget

import (
	"reflect"
	"testing"
)

func TestSupportedTargetsHaveDocumentedSkillRoots(t *testing.T) {
	want := []string{"claude", "cline", "codex", "copilot", "cursor", "gemini", "generic", "hermes", "opencode", "pi", "tableau-studio"}
	if got := SupportedTargets(); !reflect.DeepEqual(got, want) {
		t.Fatalf("SupportedTargets() = %q, want %q", got, want)
	}
	for target, wantPath := range map[string]string{
		"claude":         ".claude/skills",
		"cline":          ".cline/skills",
		"codex":          ".codex/skills",
		"copilot":        ".copilot/skills",
		"cursor":         ".cursor/skills",
		"gemini":         ".gemini/skills",
		"generic":        ".agents/skills",
		"hermes":         ".hermes/skills",
		"opencode":       ".config/opencode/skills",
		"pi":             ".pi/agent/skills",
		"tableau-studio": "Documents/My Tableau Repository/Tableau Agent/skills",
	} {
		if got, ok := TargetPath(target); !ok || got != wantPath {
			t.Errorf("TargetPath(%q) = %q, %t; want %q, true", target, got, ok, wantPath)
		}
	}
	if got, ok := TargetPath("unknown"); ok || got != "" {
		t.Fatalf("TargetPath(unknown) = %q, %t", got, ok)
	}
}
