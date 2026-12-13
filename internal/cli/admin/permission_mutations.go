package admin

import (
	"context"
	"fmt"
	"strings"

	permission "github.com/ahillspace/tadx/actions/admin/permission"
	"github.com/ahillspace/tadx/actions/batchinput"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/contentbatch"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/spf13/cobra"
)

// RunPermissionCapability applies one selected capability to a prepared permission target.
type RunPermissionCapability func(context.Context, string) (permission.Output, error)

type PermissionCreator interface {
	PrepareAdminPermissionCreate(context.Context, permission.Input, bool) (RunPermissionCapability, error)
}
type PermissionDeleter interface {
	PrepareAdminPermissionDelete(context.Context, permission.Input, bool) (RunPermissionCapability, error)
}

func newPermissionCreate(deps Dependencies) *cobra.Command {
	const operation = "admin.permission.create"
	var flags permissionMutationFlags
	cmd := mutation("create", "Create one explicit capability and mode for an exact principal.", operation,
		flags.args(operation, deps, permission.ValidateCreateInput), func(cmd *cobra.Command) error {
			run, err := deps.PermissionCreator.PrepareAdminPermissionCreate(cmd.Context(), flags.input, flags.preview)
			return runPermissionCapabilities(cmd.Context(), operation, flags.capabilities, deps.Renderer, run, err)
		})
	flags.bind(cmd, deps)
	return cmd
}

func newPermissionDelete(deps Dependencies) *cobra.Command {
	const operation = "admin.permission.delete"
	var flags permissionMutationFlags
	cmd := mutation("delete", "Delete one explicit capability and mode for an exact principal.", operation,
		flags.args(operation, deps, permission.ValidateDeleteInput), func(cmd *cobra.Command) error {
			run, err := deps.PermissionDeleter.PrepareAdminPermissionDelete(cmd.Context(), flags.input, flags.preview)
			return runPermissionCapabilities(cmd.Context(), operation, flags.capabilities, deps.Renderer, run, err)
		})
	flags.bind(cmd, deps)
	return cmd
}

type permissionMutationFlags struct {
	input        permission.Input
	capabilities []string
	preview      bool
}

func (f *permissionMutationFlags) args(operation string, deps Dependencies, validate func(permission.Input) error) cobra.PositionalArgs {
	in := &f.input
	return func(cmd *cobra.Command, args []string) error {
		if err := noArgs(operation)(cmd, args); err != nil {
			return err
		}
		if err := contentbatch.Validate(f.capabilities); err != nil {
			return clierr.Usage(operation, err)
		}
		if err := validatePermissionCapabilities(operation, in.ResourceKind, in.DefaultFor, f.capabilities, deps.PermissionCapabilities); err != nil {
			return err
		}
		in.Capability = f.capabilities[0]
		if err := validate(*in); err != nil {
			return err
		}
		if err := batchinput.User(cmd.Context(), deps.BatchTargets, in.Environment, &in.PrincipalLUID, &in.PrincipalUsername); err != nil {
			return err
		}
		for _, capability := range f.capabilities {
			batchinput.Record(cmd.Context(), batchinput.Target{Environment: in.Environment, ResourceKind: in.ResourceKind, ResourceID: in.ResourceLUID, PrincipalType: in.PrincipalType, PrincipalID: in.PrincipalLUID, Collection: in.DefaultFor, Capability: capability})
		}
		return nil
	}
}

func (f *permissionMutationFlags) bind(cmd *cobra.Command, deps Dependencies) {
	in := &f.input
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.ResourceKind, "kind", "", "exact resource kind: workbook, datasource, flow, or project")
	cmd.Flags().StringVar(&in.ResourceLUID, "id", "", "authoritative resource LUID")
	cmd.Flags().StringVar(&in.DefaultFor, "default-for", "", "project default content kind: workbooks, datasources, or flows")
	cmd.Flags().StringVar(&in.PrincipalType, "principal-type", "", "exact principal type: user or group")
	cmd.Flags().StringVar(&in.PrincipalLUID, "principal-id", "", "authoritative principal LUID")
	cmd.Flags().StringVar(&in.PrincipalUsername, "principal-username", "", "exact Tableau username for a user principal")
	cmd.MarkFlagsMutuallyExclusive("principal-id", "principal-username")
	cmd.Flags().StringArrayVar(&f.capabilities, "capability", nil, "exact Tableau capability name; repeat for multiple rules")
	cmd.Flags().StringVar(&in.Mode, "mode", "", "exact permission mode: Allow or Deny")
	cmd.Flags().BoolVar(&f.preview, "preview", false, "preview the remote mutation without performing it")
	addPermissionCapabilityHelp(cmd, deps.PermissionCapabilities)
}

func validatePermissionCapabilities(operation, kind, defaults string, values []string, capabilities func(string) []string) error {
	if capabilities == nil {
		return nil
	}
	if defaults != "" {
		kind = strings.TrimSuffix(defaults, "s")
	}
	allowed := capabilities(kind)
	for _, value := range values {
		found := false
		for _, candidate := range allowed {
			if value == candidate {
				found = true
				break
			}
		}
		if !found {
			return &errs.Error{Kind: errs.KindUsage, Operation: operation, Summary: fmt.Sprintf("unsupported %s permission capability %q", kind, value), Retryable: errs.Bool(false), CorrectiveAction: "Supported " + kind + " capabilities: " + strings.Join(allowed, ", ") + ". Select an exact --capability and review a new --preview."}
		}
	}
	return nil
}

func runPermissionCapabilities(ctx context.Context, operation string, capabilities []string, renderer Renderer, execute RunPermissionCapability, prepareErr error) error {
	if prepareErr != nil {
		// Report a shared prerequisite failure for every selected capability.
		execute = func(context.Context, string) (permission.Output, error) {
			return permission.Output{}, prepareErr
		}
	}
	if len(capabilities) == 1 {
		result, err := execute(ctx, capabilities[0])
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return renderer.Render(result)
	}
	result, err := contentbatch.Run(ctx, operation, capabilities, execute)
	if renderErr := renderer.Render(result); renderErr != nil {
		return renderErr
	}
	if err != nil {
		return clierr.Rendered(err)
	}
	return nil
}

func addPermissionCapabilityHelp(cmd *cobra.Command, capabilities func(string) []string) {
	if capabilities == nil {
		return
	}
	lines := []string{cmd.Short, "", "Supported capability names by resource kind:"}
	for _, kind := range []string{"project", "workbook", "datasource", "flow"} {
		lines = append(lines, "  "+kind+": "+strings.Join(capabilities(kind), ", "))
	}
	lines = append(lines, "", "For project defaults, --default-for selects the content kind's capabilities.")
	cmd.Long = strings.Join(lines, "\n")
	_ = cmd.RegisterFlagCompletionFunc("capability", func(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		kind, _ := cmd.Flags().GetString("kind")
		defaults, _ := cmd.Flags().GetString("default-for")
		if kind == "project" && defaults != "" {
			kind = strings.TrimSuffix(defaults, "s")
		}
		return capabilities(kind), cobra.ShellCompDirectiveNoFileComp
	})
}
