package cli

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	group "github.com/ahillspace/tadx/actions/admin/group"
	"github.com/ahillspace/tadx/internal/capability"
	admincli "github.com/ahillspace/tadx/internal/cli/admin"
	"github.com/spf13/cobra"
)

type batchGroupWriter struct{ calls atomic.Int32 }

func (w *batchGroupWriter) CreateAdminGroup(context.Context, group.CreateInput, bool) (group.CreateOutput, error) {
	w.calls.Add(1)
	return group.CreateOutput{}, nil
}
func (w *batchGroupWriter) UpdateAdminGroup(context.Context, group.UpdateInput, bool) (group.UpdateOutput, error) {
	w.calls.Add(1)
	return group.UpdateOutput{}, nil
}
func (w *batchGroupWriter) DeleteAdminGroup(context.Context, group.DeleteInput, bool) (group.DeleteOutput, error) {
	w.calls.Add(1)
	return group.DeleteOutput{}, nil
}

func TestGroupBatchValidatesAllRowsBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, verb, body string
		preview          bool
		calls            int32
	}{
		{"missing name", "create", `{"items":[{"name":"First"},{"minimum-site-role":"Viewer"}]}`, false, 0},
		{"blank name", "create", `{"items":[{"name":"First"},{"name":" "}]}`, true, 0},
		{"blank ID", "delete", `{"items":[{"id":"g1"},{"id":" "}]}`, false, 0},
		{"no changes", "update", `{"items":[{"id":"g1","new-name":"First"},{"id":"g2"}]}`, false, 0},
		{"duplicate members", "update", `{"items":[{"id":"g1","set-members":true},{"id":"g2","set-members":true,"member-id":["u1","u1"]}]}`, true, 0},
		{"empty and populated memberships", "update", `{"items":[{"id":"g1","set-members":true},{"id":"g2","set-members":true,"member-id":["u2","u1"]}]}`, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := &batchGroupWriter{}
			id := "admin.group." + tc.verb
			factory := func(renderer Renderer) *cobra.Command {
				root := &cobra.Command{Use: "tadx", SilenceErrors: true, SilenceUsage: true}
				root.AddCommand(admincli.New(admincli.Dependencies{Renderer: renderer, GroupCreator: writer, GroupUpdater: writer, GroupDeleter: writer}, id))
				return root
			}
			renderer := &batchCollector{}
			root := factory(renderer)
			path := []string{"admin", "group", tc.verb}
			command, _, err := root.Find(path)
			if err != nil {
				t.Fatal(err)
			}
			attachBatchWithOptions(root, command, capability.BatchOptions()[id], renderer, factory)
			args := append(path, "--environment", "fixture", "--batch-file", batchFile(t, tc.body))
			if tc.preview {
				args = append(args, "--preview")
			}
			root.SetArgs(args)
			err = root.ExecuteContext(t.Context())
			if got := writer.calls.Load(); got != tc.calls {
				t.Errorf("calls=%d, want %d", got, tc.calls)
			}
			if tc.calls == 0 {
				if err == nil || !strings.Contains(err.Error(), "batch item 2") {
					t.Fatalf("expected item 2 error, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
