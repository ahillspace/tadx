package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/spf13/cobra"
)

func TestDirectHelpStopsAtExecutableLeaf(t *testing.T) {
	for _, tc := range []struct {
		args string
		path string
	}{
		{"admin group remove private-id --preview --help", "admin group remove"},
		{"adm --cfg private-config grp --jsn rm private-id -h", "admin group remove"},
		{"--config=private-config admin group --json list private-query --help", "admin group list"},
		{"completion bash --help", "completion"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			root, _, _ := helpTestTree()
			root.AddCommand(NewCompletion(root))
			installCategoryHelp(root)
			root.PersistentPreRun = func(*cobra.Command, []string) { t.Fatal("help ran a hook") }
			args := strings.Fields(tc.args)
			if err := ValidateHelpArgs(root, args); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			root.SetOut(&output)
			root.SetArgs(args)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if want := renderedHelp(t, helpCommandAt(root, strings.Fields(tc.path))); output.String() != want || strings.Contains(output.String(), "private-") {
				t.Fatalf("expected focused help for %s, got %s", tc.path, output.String())
			}
		})
	}
}

func TestHelpRejectsUnknownRoutesAcrossFlags(t *testing.T) {
	for _, invocation := range []string{
		"admin group --json missing --help",
		"admin group missing --json --help",
		"admin -e private-env group missing -h",
		"admin group -f missing -h",
		"admin group -f=false missing --help",
		"admin --config private-config group missing -h",
		"admin group --config=private-config missing --help",
		"--config private-config admin group --jsn missing -h",
		"help admin group remove --json missing --help",
	} {
		t.Run(invocation, func(t *testing.T) {
			root, admin, _ := helpTestTree()
			admin.PersistentFlags().StringP("environment", "e", "", "environment")
			root.PersistentFlags().BoolP("full", "f", false, "full details")
			installCategoryHelp(root)
			err := ValidateHelpArgs(root, strings.Fields(invocation))
			path := "admin group"
			if strings.HasPrefix(invocation, "help ") {
				path += " remove"
			}
			var usage *errs.Error
			if !errors.As(err, &usage) || usage.Kind != errs.KindUsage || usage.Operation != "cli.help" ||
				usage.Summary != "unknown help path \""+path+" missing\"" || !strings.Contains(usage.CorrectiveAction, "tadx "+path+" -h") {
				t.Fatalf("expected unknown help path and nearest command, got %#v", err)
			}
		})
	}
}

func TestDirectHelpConfigFallbackRequiresSingleWord(t *testing.T) {
	root, _, _ := helpTestTree()
	installCategoryHelp(root)
	if err := ValidateHelpArgs(root, []string{"config", "--json", "--help"}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateHelpArgs(root, []string{"config", "--json", "missing", "--help"}); err == nil {
		t.Fatal("config fallback accepted an extra path component")
	}
}

func TestHelpFlagsAfterDelimiterAreInputs(t *testing.T) {
	root, _, _ := helpTestTree()
	for _, flag := range []string{"-h=true", "--help=true"} {
		if err := ValidateHelpArgs(root, []string{"admin", "group", "missing", "--", flag}); err != nil {
			t.Errorf("%s after -- triggered help validation: %v", flag, err)
		}
	}
}
