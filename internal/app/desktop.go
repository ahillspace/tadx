package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/ahillspace/tadx/actions/batchinput"
	pane "github.com/ahillspace/tadx/extensions/desktop"
	"github.com/ahillspace/tadx/internal/artifact"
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
				child := options
				child.ConfigPath = path
				return runDesktopCommand(ctx, args, child)
			}
			err := desktopdirectory.ServeInstalled(ctx, s, pane.Assets, run, previewDesktopCommand)
			return map[string]string{"status": "stopped"}, err
		},
	}
}

func previewDesktopCommand(ctx context.Context, action, kind string, count int, run func(context.Context) (map[string]any, error)) (map[string]any, desktopdirectory.Confirmation, error) {
	switch action {
	case "upload":
		return previewDesktopPublication(ctx, kind+".publish", count, run)
	case "delete":
		return previewDesktopDelete(ctx, run)
	case "move", "download":
		doc, err := run(ctx)
		return doc, nil, err
	default:
		return nil, nil, errors.New("unsupported Desktop preview")
	}
}

func runDesktopCommand(ctx context.Context, args []string, options Options) (map[string]any, error) {
	var buf bytes.Buffer
	options.Stderr = io.Discard
	code := Run(ctx, append(args, "--full", "--json"), &buf, options)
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

type desktopDeletePreviewKey struct{}
type desktopDeleteConfirmationKey struct{}

// Keep the exact request for the locked filesystem deletion inside the helper.
// The public CLI preview intentionally omits its full-directory fingerprint.
func previewDesktopDelete(ctx context.Context, run func(context.Context) (map[string]any, error)) (map[string]any, desktopdirectory.Confirmation, error) {
	var target artifact.DeleteRequest
	doc, err := run(context.WithValue(ctx, desktopDeletePreviewKey{}, &target))
	if err != nil {
		return doc, nil, err
	}
	if target.ExpectedWorkspaceID == "" || target.Expected.TreeFingerprint == "" {
		return doc, nil, errors.New("the deletion preview did not identify the workspace and its complete artifact")
	}
	return doc, func(confirmCtx context.Context) context.Context {
		return context.WithValue(confirmCtx, desktopDeleteConfirmationKey{}, target)
	}, nil
}

// Prepare single selections with the same exact destinations as a publish batch.
// The CLI uses those destinations for the preview it renders, then rechecks them
// at confirmation and at detached worker startup under the current site policy.
func previewDesktopPublication(ctx context.Context, operation string, count int, run func(context.Context) (map[string]any, error)) (map[string]any, desktopdirectory.Confirmation, error) {
	ctx = withPublicationScopes(ctx, nil)
	ctx = batchinput.WithPublicationExpectations(ctx, nil)
	ctx, _ = batchinput.Collect(ctx, operation)
	doc, err := run(ctx)
	if err != nil {
		return doc, nil, err
	}
	destinations := batchinput.PreparedPublications(ctx)
	if len(destinations) != count {
		return doc, nil, errors.New("the publication preview did not identify every selected destination")
	}
	scopes := observedPublicationScopes(ctx)
	if err := validatePublicationPreparation(publicationPreparationSnapshot{Version: 1, Operation: operation, Destinations: destinations, Scopes: scopes}, operation); err != nil {
		return doc, nil, err
	}
	return doc, func(ctx context.Context) context.Context {
		return batchinput.WithPublicationExpectations(withPublicationScopes(ctx, scopes), destinations)
	}, nil
}
