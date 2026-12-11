package app

import (
	"encoding/json"
	"path/filepath"
	"testing"

	capabilitylist "github.com/ahillspace/tadx/actions/capability/list"
)

func TestCapabilityListWorkspaceArtifacts(t *testing.T) {
	home := t.TempDir()
	options := Options{
		ConfigPath:  filepath.Join(home, "config.yaml"),
		UserHomeDir: func() (string, error) { return home, nil },
	}
	for _, full := range []bool{false, true} {
		args := []string{"capability", "list", "--domain", "workspace", "--resource", "artifact", "--json"}
		if full {
			args = append(args, "--full")
		}
		output := runCommand(t, options, args...)
		var result capabilitylist.Output
		if err := json.Unmarshal([]byte(output), &result); err != nil {
			t.Fatal(err)
		}
		items := result.Capabilities
		if result.Page.Total != 2 || len(items) != 2 || items[0].ID != "workspace.artifact.delete" || items[1].ID != "workspace.move" {
			t.Errorf("expected both workspace artifact commands for %v, got %s", args, output)
		}
	}
}
