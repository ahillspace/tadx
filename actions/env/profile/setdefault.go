package profile

import (
	"context"
	"strings"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
)

type DefaultSetter interface {
	SetDefault(context.Context, string) (bool, error)
	PreviewSetDefault(context.Context, string) (bool, error)
}
type SetDefaultAction struct{ setter DefaultSetter }

func NewSetDefault(setter DefaultSetter) *SetDefaultAction { return &SetDefaultAction{setter: setter} }

func (a *SetDefaultAction) Execute(ctx context.Context, input SetDefaultInput) (SetDefaultOutput, error) {
	if a == nil || a.setter == nil {
		return SetDefaultOutput{}, &errs.Error{ID: "env.profile.set-default.unconfigured", Kind: errs.KindRuntime, Operation: "env.profile.set-default", Summary: "Default environment selection is not configured.", Retryable: errs.Bool(false), CorrectiveAction: "Configure the environment profile store before retrying."}
	}
	if strings.TrimSpace(input.Alias) == "" {
		return SetDefaultOutput{}, &errs.Error{ID: "env.profile.set-default.usage", Kind: errs.KindUsage, Operation: "env.profile.set-default", Summary: "environment alias is required"}
	}
	setDefault := a.setter.SetDefault
	if input.Preview {
		setDefault = a.setter.PreviewSetDefault
	}
	changed, err := setDefault(ctx, input.Alias)
	if err != nil {
		return SetDefaultOutput{}, writeError("env.profile.set-default", input.Alias, input.Preview, err,
			"Default environment could not be updated.", "Review the exact environment alias, then retry.")
	}
	status := "unchanged"
	if input.Preview {
		return SetDefaultOutput{Status: "preview", DefaultEnvironment: input.Alias, WouldChange: &changed, Help: []string{"Execution selects this default environment after rechecking the alias. The configuration has not been saved."}}, nil
	}
	if changed {
		status = "updated"
	}
	return SetDefaultOutput{Status: status, DefaultEnvironment: input.Alias, Help: []string{commandhint.Environment(input.Alias, "auth", "status")}}, nil
}

type SetDefaultInput struct {
	Preview bool   `json:"preview,omitempty"`
	Alias   string `json:"alias"`
}
type SetDefaultOutput struct {
	WouldChange        *bool    `json:"would_change,omitempty"`
	Status             string   `json:"status"`
	DefaultEnvironment string   `json:"default_environment"`
	Help               []string `json:"help"`
}
