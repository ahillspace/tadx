package metric_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	pulsemetric "github.com/ahillspace/tadx/actions/pulse/metric"
	render "github.com/ahillspace/tadx/internal/output"
)

type unfollowService struct {
	subscriptions []pulsemetric.Subscription
	revalidated   []pulsemetric.Subscription
	listed        int
	deleted       []string
}

func (s *unfollowService) ListSubscriptions(context.Context, string) ([]pulsemetric.Subscription, error) {
	s.listed++
	if s.listed == 2 && s.revalidated != nil {
		return s.revalidated, nil
	}
	return s.subscriptions, nil
}
func (s *unfollowService) DeleteSubscription(_ context.Context, luid string) error {
	s.deleted = append(s.deleted, luid)
	return nil
}

func TestUnfollowResolvesOneExactRelationshipAndRevalidates(t *testing.T) {
	s := &unfollowService{subscriptions: []pulsemetric.Subscription{{LUID: "sub-1", MetricLUID: "metric-1", FollowerType: "GROUP", FollowerLUID: "group-1"}}}
	input := pulsemetric.UnfollowInput{MetricLUID: "metric-1", GroupLUID: "group-1"}
	preview, err := unfollow(context.Background(), s, s, input, true)
	if err != nil || preview.Plan.SubscriptionLUID != "sub-1" || len(s.deleted) != 0 {
		t.Fatalf("preview=%#v err=%v", preview, err)
	}
	result, err := unfollow(context.Background(), s, s, input, false)
	if err != nil || result.Result == nil || len(s.deleted) != 1 || s.deleted[0] != "sub-1" {
		t.Fatalf("output=%#v deleted=%#v err=%v", result, s.deleted, err)
	}
	if len(result.Help) != 1 || result.Help[0] != "tadx pulse metric followers --id metric-1" {
		t.Fatalf("help=%#v", result.Help)
	}
	var rendered bytes.Buffer
	if err := render.RenderWithOptions(&rendered, result, render.Options{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered.String(), "help[1]: tadx pulse metric followers --id metric-1") {
		t.Fatalf("rendered output omitted relationship help: %s", rendered.String())
	}
}

func TestUnfollowRejectsAmbiguousRelationship(t *testing.T) {
	s := &unfollowService{subscriptions: []pulsemetric.Subscription{{LUID: "sub-1", FollowerType: "USER", FollowerLUID: "user-1"}, {LUID: "sub-2", FollowerType: "USER", FollowerLUID: "user-1"}}}
	if _, err := unfollow(context.Background(), s, s, pulsemetric.UnfollowInput{MetricLUID: "metric-1", UserLUID: "user-1"}, false); err == nil {
		t.Fatal("ambiguous relationship accepted")
	}
}

func TestUnfollowAcceptsExactSubscriptionWithoutResolution(t *testing.T) {
	s := &unfollowService{}
	output, err := unfollow(context.Background(), s, s, pulsemetric.UnfollowInput{SubscriptionLUID: "sub-1"}, false)
	if err != nil || output.Result == nil || len(s.deleted) != 1 || s.deleted[0] != "sub-1" {
		t.Fatalf("output=%#v deleted=%#v err=%v", output, s.deleted, err)
	}
	if len(output.Help) != 0 {
		t.Fatalf("help=%#v", output.Help)
	}
	var rendered bytes.Buffer
	if err := render.RenderWithOptions(&rendered, output, render.Options{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered.String(), "followers --id") {
		t.Fatalf("rendered output contains malformed followers help: %s", rendered.String())
	}
	if strings.Contains(rendered.String(), "help") {
		t.Fatalf("rendered output contains unavailable help: %s", rendered.String())
	}
}

func TestUnfollowRejectsMixedAndIncompleteSelectorsBeforeRemoteCalls(t *testing.T) {
	tests := []pulsemetric.UnfollowInput{
		{},
		{SubscriptionLUID: "sub-1", MetricLUID: "metric-1"},
		{SubscriptionLUID: "sub-1", UserLUID: "user-1"},
		{SubscriptionLUID: "sub-1", GroupLUID: "group-1"},
		{MetricLUID: "metric-1"},
		{UserLUID: "user-1"},
		{GroupLUID: "group-1"},
		{MetricLUID: "metric-1", UserLUID: "user-1", GroupLUID: "group-1"},
	}
	for _, input := range tests {
		s := &unfollowService{}
		if _, err := unfollow(context.Background(), s, s, input, false); err == nil {
			t.Fatalf("invalid selectors accepted: %#v", input)
		}
		if s.listed != 0 || len(s.deleted) != 0 {
			t.Fatalf("invalid selectors caused remote calls: input=%#v listed=%d deleted=%#v", input, s.listed, s.deleted)
		}
	}
}

func TestUnfollowRejectsConflictingSubscriptionOwners(t *testing.T) {
	target := pulsemetric.Subscription{LUID: "sub-1", MetricLUID: "metric-1", FollowerType: "USER", FollowerLUID: "user-1"}
	other := pulsemetric.Subscription{LUID: "sub-1", MetricLUID: "metric-1", FollowerType: "GROUP", FollowerLUID: "group-1"}
	input := pulsemetric.UnfollowInput{MetricLUID: target.MetricLUID, UserLUID: target.FollowerLUID}
	for _, tc := range []struct {
		name          string
		preview       bool
		first, second []pulsemetric.Subscription
		reads         int
	}{
		{"preview", true, []pulsemetric.Subscription{target, other}, nil, 1},
		{"execute", false, []pulsemetric.Subscription{other, target}, nil, 1},
		{"revalidation", false, []pulsemetric.Subscription{target}, []pulsemetric.Subscription{target, other}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &unfollowService{subscriptions: tc.first, revalidated: tc.second}
			if _, err := unfollow(t.Context(), s, s, input, tc.preview); err == nil || s.listed != tc.reads || len(s.deleted) != 0 {
				t.Fatalf("reads=%d deleted=%v err=%v", s.listed, s.deleted, err)
			}
		})
	}
}

func TestUnfollowUsesCurrentRelationshipForPreparedSubscription(t *testing.T) {
	target := pulsemetric.Subscription{LUID: "sub-1", MetricLUID: "metric-1", FollowerType: "USER", FollowerLUID: "user-1"}
	for _, tc := range []struct {
		mode, expected string
		deleted        []string
	}{
		{"preview", "stale", nil},
		{"execute", target.LUID, []string{target.LUID}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			input := pulsemetric.UnfollowInput{
				Environment: "test", Site: "current", MetricLUID: target.MetricLUID, UserLUID: target.FollowerLUID,
				ExpectedSubscriptionLUID: tc.expected,
			}
			s := &unfollowService{subscriptions: []pulsemetric.Subscription{target}}
			out, err := pulsemetric.Unfollow(t.Context(), s, s, input, tc.mode == "preview")
			want := pulsemetric.UnfollowPlan{
				Mode: tc.mode, Operation: "pulse.metric.unfollow", Environment: input.Environment, Site: input.Site,
				SubscriptionLUID: target.LUID, MetricLUID: target.MetricLUID, FollowerType: target.FollowerType, FollowerLUID: target.FollowerLUID,
			}
			if err != nil || s.listed != 1 || out.Plan != want {
				t.Fatalf("plan=%#v reads=%d err=%v", out.Plan, s.listed, err)
			}
			if !slices.Equal(s.deleted, tc.deleted) {
				t.Fatalf("deleted=%v", s.deleted)
			}
		})
	}
}
