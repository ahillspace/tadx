package member

import (
	"context"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/errs"
)

type Input struct {
	Environment string
	Site        string
	GroupLUID   string
	UserLUID    string
	Username    string
}
type Member struct {
	LUID string `json:"luid"`
	Name string `json:"name,omitempty"`
}
type Group struct {
	LUID    string   `json:"luid"`
	Name    string   `json:"name"`
	Members []Member `json:"members,omitempty"`
}
type Plan struct {
	Mode        string `json:"mode"`
	Operation   string `json:"operation"`
	Environment string `json:"environment"`
	Site        string `json:"site"`
	GroupLUID   string `json:"group_luid"`
	GroupName   string `json:"group_name"`
	UserLUID    string `json:"user_luid"`
	Username    string `json:"username,omitempty"`
	NoOp        bool   `json:"no_op"`
}
type Result struct {
	Status           string `json:"status"`
	GroupLUID        string `json:"group_luid"`
	UserLUID         string `json:"user_luid"`
	Membership       string `json:"membership,omitempty"`
	Evidence         string `json:"evidence,omitempty"`
	TableauRequestID string `json:"tableau_request_id,omitempty"`
}
type Output struct {
	Plan   Plan     `json:"plan"`
	Result *Result  `json:"result,omitempty"`
	Help   []string `json:"help"`
}

func (o Output) CompactOutput() any { return o }
func (o Output) FullOutput() any    { return o }

type Resolver interface {
	ResolveGroup(context.Context, string) (Group, error)
	GroupMembers(context.Context, string) ([]Member, error)
	ResolveUsername(context.Context, string) (Member, error)
}

func (p Plan) executionOutput() Output {
	p.Mode = "execute"
	inspect := commandhint.Environment(p.Environment, "admin", "group", "inspect", "--id", p.GroupLUID, "--members")
	return Output{Plan: p, Help: []string{inspect}}
}

func (out Output) writeFailure(result Result, cause error) (Output, error) {
	plan := out.Plan
	failure := errs.MutationFailure(errs.Error{
		ID: plan.Operation + ".apply", Kind: errs.KindOperation, Operation: plan.Operation,
		Environment: plan.Environment, Site: plan.Site, Resource: plan.GroupLUID,
		Summary: "Group membership change failed.", Cause: cause, TableauRequestID: result.TableauRequestID,
		CorrectiveAction: "Inspect the exact group membership before retrying: " + out.Help[0],
	}, result.Status)
	if failure.Outcome == errs.OutcomeUnknown {
		failure.Summary = "The group membership change could not be confirmed."
	}
	out.Result = &Result{
		Status: string(failure.Outcome), GroupLUID: plan.GroupLUID, UserLUID: plan.UserLUID, TableauRequestID: failure.TableauRequestID,
	}
	return out, failure
}

func contains(items []Member, luid string) bool {
	return slices.ContainsFunc(items, func(item Member) bool { return item.LUID == luid })
}
func validateInput(in Input) string {
	if strings.TrimSpace(in.Environment) == "" || strings.TrimSpace(in.GroupLUID) == "" {
		return "--environment and --group-id are required"
	}
	if (in.UserLUID == "") == (in.Username == "") {
		return "provide exactly one of --user-id or --username"
	}
	if strings.TrimSpace(in.UserLUID) != in.UserLUID || strings.TrimSpace(in.Username) != in.Username {
		return "user selectors must not contain surrounding whitespace"
	}
	return ""
}
