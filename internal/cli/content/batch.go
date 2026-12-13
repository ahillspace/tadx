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
	prepared          map[string]preparedPull
}

type preparedPull struct {
	target batchinput.Target
	err    error
}

func (p *pullSelection) bind(command *cobra.Command, args []string, resolver batchinput.Resolver, kind, environment, workspace string) error {
	operation := kind + ".pull"
	if err := noContentArgs(operation)(command, args); err != nil {
		return err
	}
	if len(p.ids) > 0 {
		if err := contentbatch.Validate(p.ids); err != nil {
			return clierr.Usage(operation, err)
		}
		if p.name != "" || p.projectPath != "" {
			return clierr.Usage(operation, errors.New("--id cannot be combined with --name or --project"))
		}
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
	ids := p.ids
	if len(ids) == 0 {
		ids = []string{""} // A named pull has one selector and no explicit ID.
	}
	p.prepared = make(map[string]preparedPull, len(ids))
	for _, id := range ids {
		target, err := preparer.PrepareBatchPull(ctx, environment, workspace, id, p.name, p.projectPath)
		if err == nil {
			batchinput.Record(ctx, target)
			// Named datasources must recheck the list row against detail.
			if id == "" && kind != "datasource" {
				id = target.ResourceID
				p.ids = []string{id}
				p.name, p.projectPath = "", ""
			}
		}
		// A failed lookup cannot write. Report it once alongside its siblings.
		p.prepared[id] = preparedPull{target: target, err: err}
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
