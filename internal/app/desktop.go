package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	pane "github.com/ahillspace/tadx/extensions/desktop"
	desktopcli "github.com/ahillspace/tadx/internal/cli/desktop"
	"github.com/ahillspace/tadx/internal/desktopdirectory"
)

// Re-enter the public command boundary in-process, including saved site consent,
// policy and resource-specific checks, separately for each constructed operation.
func desktopCommands(options Options, configPath *string) *desktopcli.Dependencies {
	state := desktopdirectory.StateDir
	return &desktopcli.Dependencies{
		Install: func(ctx context.Context, repo, contact string, manual bool) (any, error) {
			s, e := state()
			if e != nil {
				return nil, e
			}
			return desktopdirectory.Install(ctx, s, repo, contact, manual, *configPath)
		},
		Uninstall: func(ctx context.Context) (any, error) {
			s, e := state()
			if e != nil {
				return nil, e
			}
			return desktopdirectory.Uninstall(ctx, s)
		},
		Pair: func(ctx context.Context, key string) (any, error) {
			s, e := state()
			if e != nil {
				return nil, e
			}
			return desktopdirectory.Pair(ctx, s, key)
		},
		Serve: func(ctx context.Context) (any, error) {
			s, e := state()
			if e != nil {
				return nil, e
			}
			run := func(ctx context.Context, args []string, path string) (map[string]any, error) {
				var buf bytes.Buffer
				child := options
				child.ConfigPath = path
				child.Stderr = io.Discard
				code := Run(ctx, append(args, "--full", "--json"), &buf, child)
				var result map[string]any
				if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
					return nil, errors.New("TADX returned an unreadable directory result")
				}
				if code != 0 {
					if info, ok := result["error"].(map[string]any); ok {
						if msg, ok := info["summary"].(string); ok && msg != "" {
							return result, errors.New(msg)
						}
					}
					return result, errors.New("TADX could not complete the operation")
				}
				return result, nil
			}
			err := desktopdirectory.ServeInstalled(ctx, s, pane.Assets, run)
			return map[string]string{"status": "stopped"}, err
		},
	}
}
