// Package desktop binds local Tableau Desktop setup and helper commands.
package desktop

import (
	"context"

	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/spf13/cobra"
)

type Dependencies struct {
	Install   func(ctx context.Context, manual bool) (any, error)
	Uninstall func(context.Context) (any, error)
	Pair      func(ctx context.Context, key string) (any, error)
	Serve     func(context.Context) (any, error)
}
type Renderer interface{ Render(any) error }

func New(d Dependencies, out Renderer) *cobra.Command {
	root := &cobra.Command{Use: "desktop", Short: "Manage the TADX Workspace Extension."}
	var key string
	var manual bool
	command := func(name, short string, fn func(context.Context) (any, error)) *cobra.Command {
		id := "desktop." + name
		c := &cobra.Command{Use: name, Short: short, Annotations: map[string]string{"tadx.capability": id},
			Args: func(c *cobra.Command, args []string) error {
				if err := cobra.NoArgs(c, args); err != nil {
					return clierr.Usage(id, err)
				}
				return nil
			},
			RunE: func(c *cobra.Command, _ []string) error {
				result, err := fn(c.Context())
				if err != nil {
					return &errs.Error{Operation: id, Kind: errs.KindOperation, Summary: err.Error(), Cause: err}
				}
				return out.Render(result)
			}}
		root.AddCommand(c)
		return c
	}
	install := command("install", "Install the TADX Workspace Extension in My Tableau Repository and start its login helper.", func(ctx context.Context) (any, error) { return d.Install(ctx, manual) })
	install.Flags().BoolVar(&manual, "no-startup", false, "skip login startup and run tadx desktop serve manually")
	command("uninstall", "Remove the TADX Workspace Extension, login entry and authorization.", d.Uninstall)
	pair := command("pair", "Authorize a public key for an older installation.", func(ctx context.Context) (any, error) { return d.Pair(ctx, key) })
	pair.Flags().StringVar(&key, "key", "", "public key from a legacy Tableau pane")
	_ = pair.MarkFlagRequired("key")
	command("serve", "Run the TADX Workspace Extension helper on the local loopback interface.", d.Serve)
	return root
}
