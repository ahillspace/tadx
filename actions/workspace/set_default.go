package workspace

import (
	"context"
	"errors"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
)

type SetDefaultInput struct {
	Name    string
	Preview bool
}

type SetDefaultOutput struct {
	Status    string    `json:"status"`
	Workspace Workspace `json:"workspace"`
	Help      []string  `json:"help"`
}

func (o SetDefaultOutput) CompactOutput() any {
	return struct {
		Status    string   `json:"status"`
		Workspace string   `json:"workspace"`
		Details   string   `json:"details"`
		Help      []string `json:"help"`
	}{o.Status, o.Workspace.Name, "--full", o.Help}
}
func (o SetDefaultOutput) FullOutput() any { return o }

type DefaultSetter interface {
	SetDefault(context.Context, SetDefaultInput) (Workspace, error)
}

func (a *Service) SetDefault(ctx context.Context, input SetDefaultInput) (SetDefaultOutput, error) {
	if input.Name == "" {
		return SetDefaultOutput{}, setDefaultUsage("workspace name is required")
	}
	item, err := a.Setter.SetDefault(ctx, input)
	if configurationInstalled(err) {
		return SetDefaultOutput{}, installedConfigurationError("workspace.set-default.failed", "workspace.set-default", item.ID, "The default workspace was set, but the configuration could not be made durable.", err)
	}
	if err != nil {
		retryable, correctiveAction := errs.CompleteRetryAdvice(err, "Select an available registered workspace, then retry.")
		return SetDefaultOutput{}, &errs.Error{ID: "workspace.set-default.failed", Kind: errs.KindOperation, Operation: "workspace.set-default", Resource: input.Name, Summary: "Workspace default selection failed.", Cause: err, Retryable: retryable, CorrectiveAction: correctiveAction}
	}
	if item.Name == "" || item.ID == "" || item.Root == "" {
		return SetDefaultOutput{}, setDefaultRuntimeError("workspace default selection returned an incomplete identity")
	}
	if input.Preview {
		return SetDefaultOutput{Status: "preview", Workspace: item, Help: []string{"Preview only. No workspace files or configuration changed."}}, nil
	}
	return SetDefaultOutput{Status: "default-set", Workspace: item, Help: []string{commandhint.Command("workspace", "status", "--workspace", item.Name)}}, nil
}

func setDefaultUsage(message string) error {
	return &errs.Error{ID: "workspace.set-default.usage", Kind: errs.KindUsage, Operation: "workspace.set-default", Summary: message, Cause: errors.New(message), Retryable: errs.Bool(false), CorrectiveAction: "Provide one registered workspace name."}
}
func setDefaultRuntimeError(message string) error {
	return &errs.Error{ID: "workspace.set-default.runtime", Kind: errs.KindRuntime, Operation: "workspace.set-default", Summary: message, Retryable: errs.Bool(false)}
}
