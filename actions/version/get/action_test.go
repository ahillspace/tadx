package get_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	get "github.com/ahillspace/tadx/actions/version/get"
)

type checker struct {
	calls  int
	latest get.Release
}

func (c *checker) Latest(context.Context) (get.Release, error) {
	c.calls++
	return c.latest, nil
}

func TestOfflineByDefault(t *testing.T) {
	c := &checker{}
	out, err := get.New("1.1.0", c).Execute(t.Context(), get.Input{})
	if err != nil {
		t.Fatal(err)
	}
	if c.calls != 0 || out.Version != "1.1.0" || out.Status != "installed" {
		t.Fatalf("out=%#v calls=%d", out, c.calls)
	}
}

func TestCheckReleasePrecedence(t *testing.T) {
	for _, tc := range []struct {
		current, latest string
		update          bool
	}{
		{"1.2.0", "1.2.0", false},
		{"1.1.0", "1.2.0", true},
		{"1.2.0-rc.1", "1.2.0", true},
		{"v1.2.0-rc.2", "v1.2.0-rc.10", true},
		{"1.2.0", "1.2.0-rc.1", false},
		{"1.2.0+build.1", "1.2.0+build.2", false},
		{"dev", "1.2.0", false},
		{"2.0.0custom", "1.2.0", false},
	} {
		t.Run(tc.current+" to "+tc.latest, func(t *testing.T) {
			c := &checker{latest: get.Release{
				Version:     tc.latest,
				URL:         "https://github.com/ahillspace/tadx/releases/latest",
				PublishedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			}}
			out, err := get.New(tc.current, c).Execute(t.Context(), get.Input{Check: true})
			if err != nil {
				t.Fatal(err)
			}
			want := get.Output{
				Status: "current", Version: tc.current, LatestVersion: tc.latest,
				ReleaseURL: c.latest.URL, PublishedAt: "2026-01-02T03:04:05Z",
				UpdateAvailable: tc.update,
			}
			if tc.update {
				want.Status, want.Help = "update-available", []string{"tadx update"}
			}
			if c.calls != 1 || !reflect.DeepEqual(out, want) {
				t.Fatalf("out=%#v calls=%d, want %#v and one call", out, c.calls, want)
			}
		})
	}
}
