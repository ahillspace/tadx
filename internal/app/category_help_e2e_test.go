package app

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestCategoryHelpExplainsDescendantCommandsWithoutSetup(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"admin", "group", "--help"}, []string{"create:", "--minimum-site-role", "--batch-file", "Batch ("}},
		{[]string{"admin", "group-member", "--help"}, []string{"add:", "remove:", "--group-id", "--username"}},
		{[]string{"admin", "--help"}, []string{"group:", "user:", "permission:", "group-member:"}},
		{[]string{"content", "workbook", "--help"}, []string{"publish", "pull", "--include-pds", "--file", "--destination-project-id", "--preview"}},
		{[]string{"pulse", "--help"}, []string{"definition:", "metric:", "fork", "create"}},
		{[]string{"pulse", "metric", "--help"}, []string{"--filter", "CUSTOM_N_DAYS"}},
		{[]string{"catalog", "--help"}, []string{"column:", "database:", "inspect", "update"}},
		{[]string{"workspace", "--help"}, []string{"artifact", "--path", "Use tadx workspace <resource> -h"}},
		{[]string{"workspace", "status", "--help"}, []string{"Usage: tadx workspace status", "--workspace", "--limit"}},
		{[]string{"help", "admin", "group"}, []string{"create:", "--minimum-site-role"}},
		{[]string{"adm", "grp", "-h"}, []string{"create:", "--minimum-site-role"}},
	} {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			root := t.TempDir()
			options := overviewOptions(t, root)
			// Help must work even when configured local state is unreadable as YAML.
			if err := os.WriteFile(options.ConfigPath, []byte("invalid: ["), 0600); err != nil {
				t.Fatal(err)
			}
			code, output := runOverview(t, root, tc.args, options)
			if code != 0 {
				t.Fatalf("help failed: %s", output)
			}
			for _, want := range tc.want {
				if !strings.Contains(output, want) {
					t.Errorf("category help missing %q", want)
				}
			}
			if strings.Contains(output, options.ConfigPath) {
				t.Error("help exposed configured filesystem location")
			}
		})
	}
}

func TestCategoryHelpDoesNotRenderSuppliedValuesOrChangeWithFull(t *testing.T) {
	root := t.TempDir()
	options := overviewOptions(t, root)
	var outputs []string
	for _, extra := range [][]string{nil, {"--full"}, {"--json"}} {
		args := append([]string{"admin", "group", "create", "--name", "private-input-never-render", "--env", "private-environment-never-render", "--help"}, extra...)
		before := overviewSnapshot(t, root)
		var out strings.Builder
		if code := Run(context.Background(), args, &out, options); code != 0 {
			t.Fatalf("help failed: %s", out.String())
		}
		if strings.Contains(out.String(), "never-render") {
			t.Fatal("help exposed supplied arguments")
		}
		if after := overviewSnapshot(t, root); !reflect.DeepEqual(before, after) {
			t.Fatal("help changed local state")
		}
		outputs = append(outputs, out.String())
	}
	if outputs[0] != outputs[1] || outputs[0] != outputs[2] {
		t.Fatal("presentation flags altered syntax help")
	}
}

func TestCategoryHelpRejectsUnknownRoutesWithAttachedShortFlag(t *testing.T) {
	for _, invocation := range []string{
		"admin group missing -h=true",
		"admin group -h=true missing",
		"admin group --help --config -h=true missing",
		"admin group --config -h=true missing --help",
		"admin group --json missing -h=1",
		"help admin group missing -h=true",
	} {
		t.Run(invocation, func(t *testing.T) {
			root := t.TempDir()
			code, output := runOverview(t, root, strings.Fields(invocation), overviewOptions(t, root))
			if code != 2 || !strings.Contains(output, "unknown help path") || !strings.Contains(output, "admin group missing") {
				t.Fatalf("expected unknown help path with exit 2, got %d: %s", code, output)
			}
		})
	}
}

func TestCategoryHelpPreservesMissingOptionValueGuidance(t *testing.T) {
	for _, value := range []string{"-h=true", "--help=true"} {
		t.Run(value, func(t *testing.T) {
			var out strings.Builder
			args := []string{"admin", "group", "--config", value, "missing"}
			code := Run(context.Background(), args, &out, overviewOptions(t, t.TempDir()))
			if code != 2 || !strings.Contains(out.String(), "--config requires a value; use --config=<value>") {
				t.Fatalf("expected missing config value with exit 2, got %d: %s", code, out.String())
			}
		})
	}
}
