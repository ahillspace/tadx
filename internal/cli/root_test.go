package cli_test

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	authops "github.com/ahillspace/tadx/actions/auth"
	capabilityget "github.com/ahillspace/tadx/actions/capability/get"
	capabilitylist "github.com/ahillspace/tadx/actions/capability/list"
	sessionoverview "github.com/ahillspace/tadx/actions/session/overview"
	versionget "github.com/ahillspace/tadx/actions/version/get"
	"github.com/ahillspace/tadx/internal/cli"
	desktopcli "github.com/ahillspace/tadx/internal/cli/desktop"
	envcli "github.com/ahillspace/tadx/internal/cli/env"
	versioncli "github.com/ahillspace/tadx/internal/cli/version"
	workspacecli "github.com/ahillspace/tadx/internal/cli/workspace"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/spf13/cobra"
)

type lister struct {
	calls int
	input capabilitylist.Input
}

func (a *lister) Execute(_ context.Context, input capabilitylist.Input) (capabilitylist.Output, error) {
	a.calls++
	a.input = input
	return capabilitylist.Output{Capabilities: []capabilitylist.Capability{}}, nil
}

type getter struct{ id string }

func (a *getter) Execute(_ context.Context, input capabilityget.Input) (capabilityget.Output, error) {
	a.id = input.ID
	return capabilityget.Output{Capability: capabilityget.Capability{ID: input.ID}}, nil
}

type renderer struct{ values []any }

func (r *renderer) Render(value any) error {
	r.values = append(r.values, value)
	return nil
}

type noMutationPolicy struct{}

type overview struct{}

func (overview) Execute(context.Context) (sessionoverview.Output, error) {
	return sessionoverview.Output{}, nil
}

type installedVersionGetter struct{}

func (installedVersionGetter) Execute(_ context.Context, input versionget.Input) (versionget.Output, error) {
	if input.Check {
		return versionget.Output{}, errors.New("root --version must not check releases")
	}
	return versionget.Output{Status: "installed", Version: "v1.2.3"}, nil
}

func TestRegisteredRootOverviewKeepsRootPath(t *testing.T) {
	deps := dependencies(&lister{}, &getter{}, &renderer{})
	deps.SessionOverview = overview{}
	bindings, err := cli.RegisteredCommands(cli.NewRoot(deps))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, binding := range bindings {
		if binding.CapabilityID == "session.overview" {
			found = true
			if !reflect.DeepEqual(binding.CommandPath, []string{"tadx"}) {
				t.Fatalf("root path = %v", binding.CommandPath)
			}
		} else if len(binding.CommandPath) > 0 && binding.CommandPath[0] == "tadx" {
			t.Fatalf("child path includes root prefix: %v", binding.CommandPath)
		}
	}
	if !found {
		t.Fatal("root overview is not registered")
	}
}

func (noMutationPolicy) IsRemoteMutation(string) bool { return false }

type authChecker struct{}

func (authChecker) Execute(context.Context, authops.CheckInput) (authops.CheckOutput, error) {
	return authops.CheckOutput{}, nil
}

type authStatuser struct{}

func (authStatuser) Execute(context.Context, authops.StatusInput) (authops.StatusOutput, error) {
	return authops.StatusOutput{}, nil
}

func TestRootExposesOnlyPhaseZeroExecutableCommands(t *testing.T) {
	r := &renderer{}
	cmd := cli.NewRoot(dependencies(&lister{}, &getter{}, r))

	var got []string
	for _, child := range cmd.Commands() {
		if child.Name() == "capability" {
			for _, grandchild := range child.Commands() {
				got = append(got, child.Name()+" "+grandchild.Name())
			}
		}
	}
	want := []string{"capability get", "capability list"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("commands = %v, want %v", got, want)
	}
}

func TestDesktopInstallDefaultsToLoginStartup(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		manual bool
	}{
		{[]string{"desktop", "install"}, false},
		{[]string{"desktop", "install", "--no-startup"}, true},
		{[]string{"dsk", "ist", "--nst"}, true},
	} {
		out := &renderer{}
		deps := dependencies(&lister{}, &getter{}, out)
		deps.Desktop = &desktopcli.Dependencies{
			Install: func(_ context.Context, manual bool) (any, error) { return manual, nil },
		}
		root := cli.NewRoot(deps)
		root.SetArgs(tc.args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if len(out.values) != 1 || out.values[0] != tc.manual {
			t.Errorf("%v: got manual startup %v, want %v", tc.args, out.values, tc.manual)
		}
	}
}

func TestRootVersionAliasUsesInstalledVersionHandler(t *testing.T) {
	r := &renderer{}
	deps := dependencies(&lister{}, &getter{}, r)
	deps.Version = &versioncli.Dependencies{Getter: installedVersionGetter{}, Renderer: r}
	root := cli.NewRoot(deps)
	root.SetArgs([]string{"--version"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if len(r.values) != 1 {
		t.Fatalf("rendered values = %d, want one installed version", len(r.values))
	}
	got, ok := r.values[0].(versionget.Output)
	if !ok || got.Status != "installed" || got.Version != "v1.2.3" {
		t.Fatalf("version output = %#v", r.values[0])
	}
}

func TestRootVersionRequestDetectionDoesNotInspectFlagValues(t *testing.T) {
	for _, test := range []struct {
		args []string
		want bool
	}{
		{[]string{"--version"}, true},
		{[]string{"-v"}, true},
		{[]string{"--config", "--version"}, false},
		{[]string{"--version=false"}, false},
		{[]string{"--version", "capability"}, false},
		{[]string{"capability", "--version"}, false},
	} {
		if got := cli.RootVersionRequested(test.args); got != test.want {
			t.Errorf("RootVersionRequested(%v) = %v, want %v", test.args, got, test.want)
		}
	}
}

func TestRegisteredCommandsComeFromCobraTree(t *testing.T) {
	cmd := cli.NewRoot(dependencies(&lister{}, &getter{}, &renderer{}))
	got, err := cli.RegisteredCommands(cmd)
	if err != nil {
		t.Fatal(err)
	}
	want := []cli.RegisteredCommand{
		{CapabilityID: "capability.get", CommandPath: []string{"capability", "get"}},
		{CapabilityID: "capability.list", CommandPath: []string{"capability", "list"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registrations = %#v, want %#v", got, want)
	}
}

func TestRegisteredCommandsRejectsRunnableCommandWithoutCapabilityID(t *testing.T) {
	cmd := cli.NewRoot(dependencies(&lister{}, &getter{}, &renderer{}))
	cmd.AddCommand(&cobra.Command{Use: "unregistered", Run: func(*cobra.Command, []string) {}})
	if _, err := cli.RegisteredCommands(cmd); err == nil {
		t.Fatal("RegisteredCommands() error = nil")
	}
}

func TestRootAddsEnvironmentAndAuthStatusCommands(t *testing.T) {
	profiles := &envcli.Dependencies{}
	deps := dependencies(&lister{}, &getter{}, &renderer{})
	deps.EnvironmentProfiles = profiles
	deps.Workspaces = &workspacecli.Dependencies{}
	deps.AuthChecker = authChecker{}
	deps.AuthStatuser = authStatuser{}
	root := cli.NewRoot(deps)
	registrations, err := cli.RegisteredCommands(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, registration := range registrations {
		if registration.CapabilityID == "auth.status" || len(registration.CommandPath) > 0 && (registration.CommandPath[0] == "env" || registration.CommandPath[0] == "workspace") {
			got = append(got, registration.CapabilityID)
		}
	}
	want := []string{"auth.status", "env.profile.add", "env.profile.set-default", "env.profile.get", "env.profile.list", "env.profile.remove", "env.profile.update", "workspace.artifact.delete", "workspace.move", "workspace.clean", "workspace.clone", "workspace.create", "workspace.delete", "workspace.list", "workspace.register", "workspace.set-default", "workspace.status", "workspace.unregister"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registrations = %v, want %v", got, want)
	}
}

func TestRootEnablesUnregisteredLocalCompletionCommand(t *testing.T) {
	cmd := cli.NewRoot(dependencies(&lister{}, &getter{}, &renderer{}))
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"completion", "bash"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "__start_tadx") {
		t.Fatalf("completion output = %q", output.String())
	}
	completion, _, err := cmd.Find([]string{"completion"})
	if err != nil {
		t.Fatal(err)
	}
	if completion.Annotations["tadx.capability"] != "" || completion.Annotations["tadx.grouping"] != "true" {
		t.Fatalf("completion annotations = %#v", completion.Annotations)
	}
}

func TestGroupingCommandRejectsUnknownChildWithUsageExit(t *testing.T) {
	deps := dependencies(&lister{}, &getter{}, &renderer{})
	deps.Workspaces = &workspacecli.Dependencies{}
	command := cli.NewRoot(deps)
	command.SetArgs([]string{"workspace", "not-a-command"})
	err := command.Execute()
	if err == nil || errs.ExitCode(err) != 2 {
		t.Fatalf("error=%v exit=%d", err, errs.ExitCode(err))
	}
}

func TestCapabilityListInvokesActionAndRenderer(t *testing.T) {
	a := &lister{}
	r := &renderer{}
	cmd := cli.NewRoot(dependencies(a, &getter{}, r))
	cmd.SetArgs([]string{"capability", "list", "--domain", "content", "--resource", "workbook", "--owner", "cli", "--product", "cloud", "--limit", "5", "--cursor", "10"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if a.calls != 1 || len(r.values) != 1 {
		t.Fatalf("calls = %d, rendered = %d", a.calls, len(r.values))
	}
	if a.input.Domain != "content" || a.input.Resource != "workbook" || a.input.Owner != "cli" || a.input.Product != "cloud" || a.input.Limit != 5 || a.input.Cursor != "10" {
		t.Fatalf("input = %#v", a.input)
	}
}

func TestCapabilityGetRequiresExactlyOneID(t *testing.T) {
	g := &getter{}
	cmd := cli.NewRoot(dependencies(&lister{}, g, &renderer{}))
	cmd.SetArgs([]string{"capability", "get", "capability.list"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if g.id != "capability.list" {
		t.Fatalf("ID = %q, want capability.list", g.id)
	}
}

func TestFullIsAUniversalPersistentPresentationFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--full", "capability", "list"},
		{"capability", "list", "--full"},
	} {
		mode := &cli.RenderOptions{}
		deps := dependencies(&lister{}, &getter{}, &renderer{})
		deps.RenderOptions = mode
		cmd := cli.NewRoot(deps)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute(%v) error = %v", args, err)
		}
		if !mode.Full {
			t.Fatalf("Execute(%v) did not select full output", args)
		}
	}
}

func TestJSONIsAUniversalPersistentPresentationFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--json", "capability", "list"},
		{"capability", "list", "--json"},
	} {
		mode := &cli.RenderOptions{}
		deps := dependencies(&lister{}, &getter{}, &renderer{})
		deps.RenderOptions = mode
		cmd := cli.NewRoot(deps)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute(%v) error = %v", args, err)
		}
		if !mode.JSON {
			t.Fatalf("Execute(%v) did not select JSON output", args)
		}
	}
}

func TestConfigIsAUniversalPersistentPathFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--config", "portable/config.yaml", "capability", "list"},
		{"capability", "list", "--config", "portable/config.yaml"},
	} {
		deps := dependencies(&lister{}, &getter{}, &renderer{})
		cmd := cli.NewRoot(deps)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute(%v) error = %v", args, err)
		}
		if path, err := cmd.PersistentFlags().GetString("config"); err != nil || path != "portable/config.yaml" {
			t.Fatalf("Execute(%v) config path = %q, %v", args, path, err)
		}
	}
}

func dependencies(l *lister, g *getter, r *renderer) cli.Dependencies {
	return cli.Dependencies{
		Lister:         l,
		Getter:         g,
		Renderer:       r,
		MutationPolicy: noMutationPolicy{},
		ListUse:        "list",
		ListShort:      "List registered capabilities.",
		GetUse:         "get <id>",
		GetShort:       "Get one capability.",
	}
}
