package content

import (
	"context"
	"errors"
	"path"

	"github.com/ahillspace/tadx/actions/batchinput"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/progress"
	"github.com/ahillspace/tadx/internal/contentbatch"
	"github.com/spf13/cobra"
)

// runContentSelection preserves the existing single-item result contract.
func runContentSelection[T any](ctx context.Context, operation string, selectors []string, renderer Renderer, execute func(context.Context, string) (T, error)) error {
	if len(selectors) <= 1 {
		selector := ""
		if len(selectors) == 1 {
			selector = selectors[0]
		}
		result, err := execute(ctx, selector)
		if err != nil {
			return clierr.WithOutput(result, err)
		}
		return renderer.Render(result)
	}
	result, err := contentbatch.Run(ctx, operation, selectors, execute)
	if renderErr := renderer.Render(result); renderErr != nil {
		return renderErr
	}
	if err != nil {
		return clierr.Rendered(err)
	}
	return nil
}

// runPublishSelection reports the active artifact while preserving the single
// and batch result contracts implemented by runContentSelection.
func runPublishSelection[T any](ctx context.Context, operation, kind string, artifacts []string, preview bool, renderer Renderer, reporter *progress.Reporter, publish func(context.Context, string) (T, error)) error {
	active := progress.OperationFromContext(ctx)
	if active == nil {
		active = reporter.Start(ctx, publishPreparationLabel(kind, preview))
		ctx = progress.WithOperation(ctx, active)
		defer active.Stop()
	}
	progress.SetLabel(ctx, publishSelectionLabel(kind, preview))
	return runContentSelection(ctx, operation, artifacts, renderer, func(ctx context.Context, artifact string) (T, error) {
		progress.SetLabel(ctx, publishActivityLabel(kind, artifact, preview))
		return publish(ctx, artifact)
	})
}

func publishPreparationLabel(kind string, preview bool) string {
	if preview {
		return "Preparing " + kind + " publication preview"
	}
	return "Preparing " + kind + " publication"
}

func publishSelectionLabel(kind string, preview bool) string {
	if preview {
		return "Selecting " + kind + " publication source"
	}
	return "Selecting " + kind + " source"
}

func publishActivityLabel(kind, artifact string, preview bool) string {
	name := path.Base(artifact)
	if artifact == "" || name == "." || name == "/" {
		if preview {
			return "Previewing " + kind + " publication"
		}
		return "Publishing " + kind
	}
	if preview {
		return "Previewing " + kind + " publication " + name
	}
	return "Publishing " + kind + " " + name
}

type pullBatchPreparer interface {
	PrepareBatchPull(ctx context.Context, environment, workspace, luid, name, projectPath string) (batchinput.Target, error)
}

type pullSelection struct {
	ids               []string
	name, projectPath string
	target            batchinput.Target
	err               error
}

func (p *pullSelection) bind(command *cobra.Command, args []string, resolver batchinput.Resolver, kind, environment, workspace string) error {
	operation := kind + ".pull"
	if err := noContentArgs(operation)(command, args); err != nil {
		return err
	}
	var luid string
	if len(p.ids) > 0 {
		if err := contentbatch.Validate(p.ids); err != nil {
			return clierr.Usage(operation, err)
		}
		if p.name != "" || p.projectPath != "" {
			return clierr.Usage(operation, errors.New("--id cannot be combined with --name or --project"))
		}
		luid = p.ids[0]
	} else if kind == "workbook" {
		if p.name == "" {
			return clierr.Usage(operation, errors.New("one of --id or --name is required"))
		}
	} else if p.name == "" || p.projectPath == "" {
		return clierr.Usage(operation, errors.New("use --id or both --name and --project"))
	}
	ctx := command.Context()
	if !batchinput.Active(ctx) {
		return nil
	}
	preparer, ok := resolver.(pullBatchPreparer)
	if !ok {
		return errors.New("authoritative content pull batch preparation is not configured")
	}
	p.target, p.err = preparer.PrepareBatchPull(ctx, environment, workspace, luid, p.name, p.projectPath)
	// Failed lookups cannot write. Keep the failure on this row, without
	// retrying the unresolved selector during parallel execution.
	if p.err == nil {
		batchinput.Record(ctx, p.target)
		// Datasource pulls recheck the named list row against detail before
		// downloading. They verify the prepared ID during that resolution.
		if kind != "datasource" {
			p.ids = []string{p.target.ResourceID}
			p.name, p.projectPath = "", ""
		}
	}
	return nil
}

func validateArtifactSelection(paths []string, kind, name string) error {
	if err := contentbatch.Validate(paths); err != nil {
		return err
	}
	if len(paths) > 1 && name != "" {
		return errors.New("--name requires one --artifact; batch publication preserves each artifact name")
	}
	for _, path := range paths {
		if err := validateManagedArtifactPath(path, kind); err != nil {
			return err
		}
	}
	return nil
}
