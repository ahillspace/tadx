package app

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestAuthStatusSettingsRecovery(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(name, root)
	}
	defaultPath, err := config.UserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	explicitPath := filepath.Join(root, "custom settings.yaml")
	for _, path := range []string{defaultPath, explicitPath} {
		args := []string{"auth", "status", "--json"}
		hint := "env add --help"
		if path == explicitPath {
			args = append(args, "--config", path)
			hint = commandhint.Command("--config", path, "env", "add", "--help")
		}
		failure := profileRecoveryError(t, Options{}, args...)
		if failure.ID != "auth.status.resolve" || failure.Phase != errs.PhaseSetup || failure.Outcome != errs.OutcomeNotAttempted || failure.Prerequisite == nil || failure.Prerequisite.Kind != "configuration" || failure.Prerequisite.Resource != path {
			t.Fatalf("missing settings failure = %+v", failure)
		}
		if !strings.Contains(failure.CorrectiveAction, hint) || strings.Contains(failure.CorrectiveAction, "--workspace") {
			t.Fatalf("missing settings advice = %q", failure.CorrectiveAction)
		}
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected missing settings after auth status, got %v", err)
		}
	}
	if err := os.WriteFile(explicitPath, []byte("version: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	failure := profileRecoveryError(t, Options{}, "auth", "status", "--config", explicitPath, "--json")
	if !strings.Contains(failure.CorrectiveAction, "Correct the reported field") || strings.Contains(failure.CorrectiveAction, "env add") {
		t.Fatalf("malformed settings advice = %q", failure.CorrectiveAction)
	}
}

func profileRecoveryError(t *testing.T, options Options, args ...string) errs.Payload {
	t.Helper()
	code, out := resilienceRun(t, options, args...)
	var result errs.Envelope
	if code != 1 || json.Unmarshal([]byte(out), &result) != nil || result.Error.CorrectiveAction == "" {
		t.Fatalf("%v exit=%d output=%s", args, code, out)
	}
	return result.Error
}
