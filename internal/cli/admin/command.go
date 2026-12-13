// Package admin contains thin Cobra plumbing for Tableau administration commands.
package admin

import (
	"context"
	"errors"

	groupops "github.com/ahillspace/tadx/actions/admin/group"
	groupmember "github.com/ahillspace/tadx/actions/admin/group/member"
	permissioninspect "github.com/ahillspace/tadx/actions/admin/permission/inspect"
	userops "github.com/ahillspace/tadx/actions/admin/user"
	"github.com/ahillspace/tadx/actions/batchinput"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/commandset"
	"github.com/spf13/cobra"
)

type Renderer interface{ Render(any) error }
type UserLister interface {
	ListAdminUsers(context.Context, userops.ListInput) (userops.ListOutput, error)
}
type UserInspector interface {
	InspectAdminUser(context.Context, userops.InspectInput) (userops.InspectOutput, error)
}
type UserCreator interface {
	CreateAdminUser(context.Context, userops.CreateInput, bool) (userops.CreateOutput, error)
}
type UserUpdater interface {
	UpdateAdminUser(context.Context, userops.UpdateInput, bool) (userops.UpdateOutput, error)
}
type UserDeleter interface {
	DeleteAdminUser(context.Context, userops.DeleteInput, bool) (userops.DeleteOutput, error)
}
type GroupLister interface {
	ListAdminGroups(context.Context, groupops.ListInput) (groupops.ListOutput, error)
}
type GroupInspector interface {
	InspectAdminGroup(context.Context, groupops.InspectInput) (groupops.InspectOutput, error)
}
type GroupCreator interface {
	CreateAdminGroup(context.Context, groupops.CreateInput, bool) (groupops.CreateOutput, error)
}
type GroupUpdater interface {
	UpdateAdminGroup(context.Context, groupops.UpdateInput, bool) (groupops.UpdateOutput, error)
}
type GroupDeleter interface {
	DeleteAdminGroup(context.Context, groupops.DeleteInput, bool) (groupops.DeleteOutput, error)
}
type GroupMemberAdder interface {
	AddAdminGroupMember(context.Context, groupmember.Input, bool) (groupmember.Output, error)
}
type GroupMemberRemover interface {
	RemoveAdminGroupMember(context.Context, groupmember.Input, bool) (groupmember.Output, error)
}
type PermissionInspector interface {
	InspectAdminPermission(context.Context, permissioninspect.Input) (permissioninspect.Output, error)
}

type Dependencies struct {
	PermissionCapabilities func(string) []string
	PermissionCreator      PermissionCreator
	PermissionDeleter      PermissionDeleter
	UserLister             UserLister
	UserInspector          UserInspector
	UserCreator            UserCreator
	UserUpdater            UserUpdater
	UserDeleter            UserDeleter
	GroupLister            GroupLister
	GroupInspector         GroupInspector
	GroupCreator           GroupCreator
	GroupUpdater           GroupUpdater
	GroupDeleter           GroupDeleter
	GroupMemberAdder       GroupMemberAdder
	GroupMemberRemover     GroupMemberRemover
	PermissionInspector    PermissionInspector
	Renderer               Renderer
	BatchTargets           batchinput.Resolver
}

func New(deps Dependencies, selected ...string) *cobra.Command {
	selection := commandset.Selected(selected)
	command := &cobra.Command{Use: "admin", Short: "Administer Tableau users, groups, and permissions"}
	user := &cobra.Command{Use: "user", Short: "Administer site users"}
	selection.Add(user, "admin.user.list", func() *cobra.Command { return newUserList(deps) })
	selection.Add(user, "admin.user.inspect", func() *cobra.Command { return newUserInspect(deps) })
	selection.Add(user, "admin.user.create", func() *cobra.Command { return newUserCreate(deps) })
	selection.Add(user, "admin.user.update", func() *cobra.Command { return newUserUpdate(deps) })
	selection.Add(user, "admin.user.delete", func() *cobra.Command { return newUserDelete(deps) })
	group := &cobra.Command{Use: "group", Short: "Administer site groups"}
	selection.Add(group, "admin.group.list", func() *cobra.Command { return newGroupList(deps) })
	selection.Add(group, "admin.group.inspect", func() *cobra.Command { return newGroupInspect(deps) })
	selection.Add(group, "admin.group.create", func() *cobra.Command { return newGroupCreate(deps) })
	selection.Add(group, "admin.group.update", func() *cobra.Command { return newGroupUpdate(deps) })
	selection.Add(group, "admin.group.delete", func() *cobra.Command { return newGroupDelete(deps) })
	member := &cobra.Command{Use: "group-member", Short: "Change direct group membership"}
	selection.Add(member, "admin.group.member.add", func() *cobra.Command { return newGroupMemberAdd(deps) })
	selection.Add(member, "admin.group.member.remove", func() *cobra.Command { return newGroupMemberRemove(deps) })
	permission := &cobra.Command{Use: "permission", Short: "Manage exact permission rules"}
	selection.Add(permission, "admin.permission.inspect", func() *cobra.Command { return newPermissionInspect(deps) })
	selection.Add(permission, "admin.permission.create", func() *cobra.Command { return newPermissionCreate(deps) })
	selection.Add(permission, "admin.permission.delete", func() *cobra.Command { return newPermissionDelete(deps) })
	command.AddCommand(user, group, member, permission)
	return command
}

func newGroupMemberAdd(deps Dependencies) *cobra.Command {
	var in groupmember.Input
	var preview bool
	cmd := mutation("add", "Add one user to one group.", "admin.group.member.add", func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.group.member.add")(cmd, args); err != nil {
			return err
		}
		if err := requireMutation(cmd, "admin.group.member.add", in.Environment); err != nil {
			return err
		}
		if in.GroupLUID == "" || (in.UserLUID == "") == (in.Username == "") {
			return clierr.Usage("admin.group.member.add", errors.New("--group-id and exactly one of --user-id or --username are required"))
		}
		if err := batchinput.User(cmd.Context(), deps.BatchTargets, in.Environment, &in.UserLUID, &in.Username); err != nil {
			return err
		}
		batchinput.Record(cmd.Context(), batchinput.Target{Environment: in.Environment, ResourceKind: "group", ResourceID: in.GroupLUID, PrincipalType: "user", PrincipalID: in.UserLUID})
		return nil
	}, func(cmd *cobra.Command) error {
		out, err := deps.GroupMemberAdder.AddAdminGroupMember(cmd.Context(), in, preview)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	})
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.GroupLUID, "group-id", "", "authoritative group LUID")
	cmd.Flags().StringVar(&in.UserLUID, "user-id", "", "authoritative user LUID")
	cmd.Flags().StringVar(&in.Username, "username", "", "exact site username, never a display name; mutually exclusive with --user-id")
	cmd.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return cmd
}

func newGroupMemberRemove(deps Dependencies) *cobra.Command {
	var in groupmember.Input
	var preview bool
	cmd := mutation("remove", "Remove one user from one group.", "admin.group.member.remove", func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.group.member.remove")(cmd, args); err != nil {
			return err
		}
		if err := requireMutation(cmd, "admin.group.member.remove", in.Environment); err != nil {
			return err
		}
		if in.GroupLUID == "" || (in.UserLUID == "") == (in.Username == "") {
			return clierr.Usage("admin.group.member.remove", errors.New("--group-id and exactly one of --user-id or --username are required"))
		}
		if err := batchinput.User(cmd.Context(), deps.BatchTargets, in.Environment, &in.UserLUID, &in.Username); err != nil {
			return err
		}
		batchinput.Record(cmd.Context(), batchinput.Target{Environment: in.Environment, ResourceKind: "group", ResourceID: in.GroupLUID, PrincipalType: "user", PrincipalID: in.UserLUID})
		return nil
	}, func(cmd *cobra.Command) error {
		out, err := deps.GroupMemberRemover.RemoveAdminGroupMember(cmd.Context(), in, preview)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	})
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.GroupLUID, "group-id", "", "authoritative group LUID")
	cmd.Flags().StringVar(&in.UserLUID, "user-id", "", "authoritative user LUID")
	cmd.Flags().StringVar(&in.Username, "username", "", "exact site username, never a display name; mutually exclusive with --user-id")
	cmd.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return cmd
}

func newUserList(deps Dependencies) *cobra.Command {
	var input userops.ListInput
	cmd := &cobra.Command{Use: "list", Short: "List site users with bounded live reads or explicit --all.", Annotations: map[string]string{"tadx.capability": "admin.user.list"}, Args: noArgs("admin.user.list"), RunE: func(cmd *cobra.Command, _ []string) error {
		out, err := deps.UserLister.ListAdminUsers(cmd.Context(), input)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	}}
	cmd.Flags().StringVar(&input.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	cmd.Flags().StringVar(&input.Name, "name", "", "exact username filter")
	cmd.Flags().StringVar(&input.SiteRole, "site-role", "", "exact site-role filter")
	cmd.Flags().BoolVar(&input.All, "all", false, "return all matching records, up to 10000; cannot combine with --limit")
	cmd.Flags().IntVar(&input.Limit, "limit", 0, "maximum users to render, up to 10000")
	cmd.Flags().StringVar(&input.Cursor, "cursor", "", "opaque continuation cursor")
	cmd.MarkFlagsMutuallyExclusive("all", "limit")
	cmd.MarkFlagsMutuallyExclusive("all", "cursor")
	cmd.Flags().BoolVar(&input.Cache, "cache", false, "read indexed local cache data without contacting Tableau")
	return cmd
}
func newUserInspect(deps Dependencies) *cobra.Command {
	var in userops.InspectInput
	var id, name, username string
	cmd := &cobra.Command{Use: "inspect", Short: "Inspect one exact site user.", Annotations: map[string]string{"tadx.capability": "admin.user.inspect"}, Args: func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.user.inspect")(cmd, args); err != nil {
			return err
		}
		if name != "" && username != "" {
			return clierr.Usage("admin.user.inspect", errors.New("--name and --username select the same exact login; provide only one"))
		}
		login := name
		if username != "" {
			login = username
		}
		if (id == "") == (login == "") {
			return clierr.Usage("admin.user.inspect", errors.New("use exactly one of --id, --name, or --username"))
		}
		in.Selector = userops.Selector{LUID: id, Username: login}
		return nil
	}, RunE: func(cmd *cobra.Command, _ []string) error {
		out, err := deps.UserInspector.InspectAdminUser(cmd.Context(), in)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	}}
	cmd.Flags().StringVar(&in.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	cmd.Flags().StringVar(&id, "id", "", "authoritative user LUID")
	cmd.Flags().StringVar(&name, "name", "", "exact Tableau username")
	cmd.Flags().StringVar(&username, "username", "", "exact Tableau login; equivalent to --name, not a display name")
	cmd.MarkFlagsMutuallyExclusive("id", "name", "username")
	cmd.Flags().BoolVar(&in.Cache, "cache", false, "read indexed local cache data without contacting Tableau")
	return cmd
}
func newUserCreate(deps Dependencies) *cobra.Command {
	var in userops.CreateInput
	var preview bool
	cmd := mutation("create", "Add one exact site user.", "admin.user.create", func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.user.create")(cmd, args); err != nil {
			return err
		}
		if err := requireMutation(cmd, "admin.user.create", in.Environment); err != nil {
			return err
		}
		return userops.ValidateCreateInput(in)
	}, func(cmd *cobra.Command) error {
		out, err := deps.UserCreator.CreateAdminUser(cmd.Context(), in, preview)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	})
	cmd.Long = "Add one exact site user.\n\nProvide exactly one of --auth-setting or --idp-configuration-id."
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.Name, "name", "", "exact username or email")
	cmd.Flags().StringVar(&in.SiteRole, "site-role", "", "explicit site role")
	cmd.Flags().StringVar(&in.AuthSetting, "auth-setting", "", "authentication setting: ServerDefault, SAML, OpenID, or TableauIDWithMFA (availability depends on the site)")
	cmd.Flags().StringVar(&in.IdPConfigurationID, "idp-configuration-id", "", "explicit IdP configuration LUID")
	cmd.Flags().StringVar(&in.IdentityPoolName, "identity-pool", "", "explicit identity-pool name")
	cmd.Flags().StringVar(&in.Email, "email", "", "notification email address")
	cmd.Flags().StringVar(&in.Language, "language", "", "explicit language code")
	cmd.Flags().StringVar(&in.Locale, "locale", "", "explicit locale code")
	cmd.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return cmd
}
func newUserUpdate(deps Dependencies) *cobra.Command {
	var in userops.UpdateInput
	var preview bool
	var fullName, email, siteRole, auth, identityPool, idp, language, locale string
	cmd := mutation("update", "Update one exact site user.", "admin.user.update", func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.user.update")(cmd, args); err != nil {
			return err
		}
		if err := requireMutation(cmd, "admin.user.update", in.Environment); err != nil {
			return err
		}
		if (in.UserLUID == "") == (in.Username == "") {
			return clierr.Usage("admin.user.update", errors.New("use exactly one of --id or --username"))
		}
		setString(cmd, "full-name", fullName, &in.FullName)
		setString(cmd, "email", email, &in.Email)
		setString(cmd, "site-role", siteRole, &in.SiteRole)
		setString(cmd, "auth-setting", auth, &in.AuthSetting)
		setString(cmd, "identity-pool", identityPool, &in.IdentityPoolName)
		setString(cmd, "idp-configuration-id", idp, &in.IdPConfigurationID)
		setString(cmd, "language", language, &in.Language)
		setString(cmd, "locale", locale, &in.Locale)
		if err := userops.ValidateUpdateInput(in); err != nil {
			return err
		}
		// Keep the exact username for comparison with the resolved user's details.
		username := in.Username
		if err := batchinput.User(cmd.Context(), deps.BatchTargets, in.Environment, &in.UserLUID, &username); err != nil {
			return err
		}
		batchinput.Record(cmd.Context(), batchinput.Target{Environment: in.Environment, ResourceKind: "user", ResourceID: in.UserLUID})
		return nil
	}, func(cmd *cobra.Command) error {
		out, err := deps.UserUpdater.UpdateAdminUser(cmd.Context(), in, preview)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	})
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.UserLUID, "id", "", "authoritative user LUID")
	cmd.Flags().StringVar(&in.Username, "username", "", "exact Tableau username")
	cmd.MarkFlagsMutuallyExclusive("id", "username")
	cmd.Flags().StringVar(&fullName, "full-name", "", "full name (Tableau Server, server administrators only)")
	cmd.Flags().StringVar(&email, "email", "", "explicit notification email")
	cmd.Flags().StringVar(&siteRole, "site-role", "", "explicit site role")
	cmd.Flags().StringVar(&auth, "auth-setting", "", "authentication setting: ServerDefault, SAML, OpenID, or TableauIDWithMFA (availability depends on the site)")
	cmd.Flags().StringVar(&identityPool, "identity-pool", "", "explicit identity-pool name")
	cmd.Flags().StringVar(&idp, "idp-configuration-id", "", "explicit IdP configuration LUID")
	cmd.Flags().StringVar(&language, "language", "", "explicit language code")
	cmd.Flags().StringVar(&locale, "locale", "", "explicit locale code")
	cmd.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return cmd
}
func newUserDelete(deps Dependencies) *cobra.Command {
	var in userops.DeleteInput
	var preview bool
	cmd := mutation("delete", "Remove one exact site user.", "admin.user.delete", func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.user.delete")(cmd, args); err != nil {
			return err
		}
		if err := requireMutation(cmd, "admin.user.delete", in.Environment); err != nil {
			return err
		}
		if (in.UserLUID == "") == (in.Username == "") {
			return clierr.Usage("admin.user.delete", errors.New("use exactly one of --id or --username"))
		}
		if err := userops.ValidateDeleteInput(in); err != nil {
			return err
		}
		// Retain the exact username to check the pinned user's details.
		username := in.Username
		if err := batchinput.User(cmd.Context(), deps.BatchTargets, in.Environment, &in.UserLUID, &username); err != nil {
			return err
		}
		batchinput.Record(cmd.Context(), batchinput.Target{Environment: in.Environment, ResourceKind: "user", ResourceID: in.UserLUID})
		return nil
	}, func(cmd *cobra.Command) error {
		out, err := deps.UserDeleter.DeleteAdminUser(cmd.Context(), in, preview)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	})
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.UserLUID, "id", "", "authoritative user LUID")
	cmd.Flags().StringVar(&in.Username, "username", "", "exact Tableau username")
	cmd.MarkFlagsMutuallyExclusive("id", "username")
	cmd.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return cmd
}

func newGroupList(deps Dependencies) *cobra.Command {
	var in groupops.ListInput
	cmd := &cobra.Command{Use: "list", Short: "List groups with bounded live reads or explicit --all.", Annotations: map[string]string{"tadx.capability": "admin.group.list"}, Args: noArgs("admin.group.list"), RunE: func(cmd *cobra.Command, _ []string) error {
		out, err := deps.GroupLister.ListAdminGroups(cmd.Context(), in)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	}}
	cmd.Flags().StringVar(&in.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	cmd.Flags().StringVar(&in.Name, "name", "", "exact group-name filter")
	cmd.Flags().StringVar(&in.Domain, "domain", "", "exact directory-domain filter")
	cmd.Flags().BoolVar(&in.All, "all", false, "return all matching records, up to 10000; cannot combine with --limit")
	cmd.Flags().IntVar(&in.Limit, "limit", 0, "maximum groups to render, up to 10000")
	cmd.Flags().StringVar(&in.Cursor, "cursor", "", "opaque continuation cursor")
	cmd.MarkFlagsMutuallyExclusive("all", "limit")
	cmd.MarkFlagsMutuallyExclusive("all", "cursor")
	cmd.Flags().BoolVar(&in.Cache, "cache", false, "read indexed local cache data without contacting Tableau")
	return cmd
}
func newGroupInspect(deps Dependencies) *cobra.Command {
	var in groupops.InspectInput
	var id, name string
	cmd := &cobra.Command{Use: "inspect", Short: "Inspect one exact group.", Annotations: map[string]string{"tadx.capability": "admin.group.inspect"}, Args: func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.group.inspect")(cmd, args); err != nil {
			return err
		}
		if (id == "") == (name == "") {
			return clierr.Usage("admin.group.inspect", errors.New("use exactly one of --id or --name"))
		}
		in.Selector = groupops.Selector{LUID: id, Name: name}
		return nil
	}, RunE: func(cmd *cobra.Command, _ []string) error {
		out, err := deps.GroupInspector.InspectAdminGroup(cmd.Context(), in)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	}}
	cmd.Flags().StringVar(&in.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	cmd.Flags().StringVar(&id, "id", "", "authoritative group LUID")
	cmd.Flags().StringVar(&name, "name", "", "exact group name")
	cmd.Flags().BoolVar(&in.IncludeMembers, "members", false, "include all observed direct members")
	cmd.Flags().BoolVar(&in.Cache, "cache", false, "read indexed local cache data without contacting Tableau")
	return cmd
}
func newGroupCreate(deps Dependencies) *cobra.Command {
	var in groupops.CreateInput
	var external bool
	var preview bool
	cmd := mutation("create", "Create one exact group.", "admin.group.create", func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.group.create")(cmd, args); err != nil {
			return err
		}
		if err := requireMutation(cmd, "admin.group.create", in.Environment); err != nil {
			return err
		}
		if cmd.Flags().Changed("external-user-enabled") {
			in.ExternalUserEnabled = &external
		}
		return groupops.ValidateCreateInput(in)
	}, func(cmd *cobra.Command) error {
		out, err := deps.GroupCreator.CreateAdminGroup(cmd.Context(), in, preview)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	})
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.Name, "name", "", "exact group name")
	cmd.Flags().StringVar(&in.MinimumSiteRole, "minimum-site-role", "", "explicit minimum site role")
	cmd.Flags().BoolVar(&external, "external-user-enabled", false, "explicit on-demand external-user setting")
	cmd.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return cmd
}
func newGroupUpdate(deps Dependencies) *cobra.Command {
	var in groupops.UpdateInput
	var name, role string
	var external, setMembers, preview bool
	var members []string
	cmd := mutation("update", "Update one exact group.", "admin.group.update", func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.group.update")(cmd, args); err != nil {
			return err
		}
		if err := requireMutation(cmd, "admin.group.update", in.Environment); err != nil {
			return err
		}
		if in.GroupLUID == "" {
			return clierr.Usage("admin.group.update", errors.New("--id is required"))
		}
		setString(cmd, "name", name, &in.Name)
		setString(cmd, "new-name", name, &in.Name)
		setString(cmd, "minimum-site-role", role, &in.MinimumSiteRole)
		if cmd.Flags().Changed("external-user-enabled") {
			in.ExternalUserEnabled = &external
		}
		if len(members) > 0 && !setMembers {
			return clierr.Usage("admin.group.update", errors.New("--member-id requires --set-members"))
		}
		in.MembershipSet = setMembers
		if setMembers {
			in.DesiredMemberLUIDs = append([]string(nil), members...)
		}
		return groupops.ValidateUpdateInput(&in)
	}, func(cmd *cobra.Command) error {
		out, err := deps.GroupUpdater.UpdateAdminGroup(cmd.Context(), in, preview)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	})
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.GroupLUID, "id", "", "authoritative group LUID")
	cmd.Flags().StringVar(&name, "new-name", "", "explicit new group name")
	cmd.Flags().StringVar(&name, "name", "", "compatibility alias for --new-name")
	_ = cmd.Flags().MarkHidden("name")
	cmd.MarkFlagsMutuallyExclusive("name", "new-name")
	cmd.Flags().StringVar(&role, "minimum-site-role", "", "explicit minimum site role")
	cmd.Flags().BoolVar(&external, "external-user-enabled", false, "explicit on-demand external-user setting")
	cmd.Flags().BoolVar(&setMembers, "set-members", false, "converge direct membership to the repeated --member-id values, including an empty set")
	cmd.Flags().StringArrayVar(&members, "member-id", nil, "authoritative desired direct-member LUID; repeat for each member")
	cmd.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return cmd
}
func newGroupDelete(deps Dependencies) *cobra.Command {
	var in groupops.DeleteInput
	var preview bool
	cmd := mutation("delete", "Delete one exact group.", "admin.group.delete", func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.group.delete")(cmd, args); err != nil {
			return err
		}
		if err := requireMutation(cmd, "admin.group.delete", in.Environment); err != nil {
			return err
		}
		if in.GroupLUID == "" {
			return clierr.Usage("admin.group.delete", errors.New("--id is required"))
		}
		return groupops.ValidateDeleteInput(in)
	}, func(cmd *cobra.Command) error {
		out, err := deps.GroupDeleter.DeleteAdminGroup(cmd.Context(), in, preview)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	})
	cmd.Flags().StringVar(&in.Environment, "environment", "", "explicit write environment alias")
	cmd.Flags().StringVar(&in.GroupLUID, "id", "", "authoritative group LUID")
	cmd.Flags().BoolVar(&preview, "preview", false, "preview the remote mutation without performing it")
	return cmd
}
func newPermissionInspect(deps Dependencies) *cobra.Command {
	var in permissioninspect.Input
	cmd := &cobra.Command{Use: "inspect", Short: "Inspect permission rules for one exact resource.", Annotations: map[string]string{"tadx.capability": "admin.permission.inspect"}, Args: func(cmd *cobra.Command, args []string) error {
		if err := noArgs("admin.permission.inspect")(cmd, args); err != nil {
			return err
		}
		if in.ResourceKind == "" || in.ResourceLUID == "" {
			return clierr.Usage("admin.permission.inspect", errors.New("--kind and --id are required"))
		}
		if in.PrincipalUsername != "" && (in.PrincipalLUID != "" || in.PrincipalType != "user") {
			return clierr.Usage("admin.permission.inspect", errors.New("--principal-username requires --principal-type user and is mutually exclusive with --principal-id"))
		}
		return nil
	}, RunE: func(cmd *cobra.Command, _ []string) error {
		out, err := deps.PermissionInspector.InspectAdminPermission(cmd.Context(), in)
		if err != nil {
			return clierr.WithOutput(out, err)
		}
		return deps.Renderer.Render(out)
	}}
	cmd.Flags().StringVar(&in.Environment, "environment", "", "exact environment alias; defaults to the configured read environment")
	cmd.Flags().StringVar(&in.ResourceKind, "kind", "", "exact resource kind: workbook, datasource, flow, or project")
	cmd.Flags().StringVar(&in.ResourceLUID, "id", "", "authoritative resource LUID")
	cmd.Flags().StringVar(&in.DefaultFor, "default-for", "", "project default content kind: workbooks, datasources, or flows")
	cmd.Flags().StringVar(&in.PrincipalType, "principal-type", "", "exact principal type: user or group")
	cmd.Flags().StringVar(&in.PrincipalLUID, "principal-id", "", "authoritative principal LUID filter")
	cmd.Flags().StringVar(&in.PrincipalUsername, "principal-username", "", "exact site username filter; mutually exclusive with --principal-id")
	cmd.Flags().StringVar(&in.Capability, "capability", "", "exact capability-name filter")
	return cmd
}

func mutation(use, short, capability string, args cobra.PositionalArgs, run func(*cobra.Command) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Annotations: map[string]string{"tadx.capability": capability}, Args: args, RunE: func(cmd *cobra.Command, _ []string) error { return run(cmd) }}
}
func noArgs(operation string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.NoArgs(cmd, args); err != nil {
			return clierr.Usage(operation, err)
		}
		return nil
	}
}
func requireMutation(_ *cobra.Command, operation, environment string) error {
	if environment == "" {
		return clierr.Usage(operation, errors.New("--environment is required for remote mutation"))
	}
	return nil
}
func setString(cmd *cobra.Command, name, value string, target **string) {
	if cmd.Flags().Changed(name) {
		copy := value
		*target = &copy
	}
}
