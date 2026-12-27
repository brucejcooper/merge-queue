package queue

import (
	"strings"
	"testing"
	"time"
)

// gates is c with what a queue must have to hold anything back.
func gates(c Config) Config {
	c.Checks, c.Approvers, c.Approvals = []string{"pr / check"}, []string{"ann"}, 1
	return c
}

// A queue that would let everything in, or nothing ever, is refused at its start.
func TestAQueueThatHoldsNothingBackIsRefused(t *testing.T) {
	for what, c := range map[string]struct {
		change func(*Config)
		says   string
	}{
		"as it should be":                 {func(c *Config) {}, ""},
		"two approvals, of two":           {func(c *Config) { c.Approvals, c.Approvers = 2, []string{"ann", "bob"} }, ""},
		"no checks":                       {func(c *Config) { c.Checks = nil }, "checks:"},
		"empty checks":                    {func(c *Config) { c.Checks = []string{} }, "checks:"},
		"only checks of some paths":       {func(c *Config) { c.Checks, c.ChecksIf = nil, []CheckIf{{Check: "vm / test", Paths: []string{"vm"}}} }, "checks:"},
		"no approvals":                    {func(c *Config) { c.Approvals = 0 }, "approvals:"},
		"approvals below none":            {func(c *Config) { c.Approvals = -1 }, "approvals:"},
		"no approvers":                    {func(c *Config) { c.Approvers = nil }, "approvers:"},
		"two approvals, of one":           {func(c *Config) { c.Approvals = 2 }, "approvers:"},
		"two approvals, of one, twice so": {func(c *Config) { c.Approvals, c.Approvers = 2, []string{"ann", "Ann"} }, "approvers:"},
	} {
		q := &Queue{C: gates(Config{}), File: t.TempDir() + "/none"}
		c.change(&q.C)
		if err := q.Load(); (err == nil) != (c.says == "") || err != nil && !strings.HasPrefix(err.Error(), c.says) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// A path that can match nothing stops the queue at its start, rather than let in what it was to hold.
func TestAPathThatMatchesNothingIsRefused(t *testing.T) {
	of := func(paths ...string) *Queue {
		return &Queue{C: gates(Config{ChecksIf: []CheckIf{{Check: "vm / test", Paths: paths}}}), File: t.TempDir() + "/none"}
	}
	for _, p := range []string{"deploy/bastion/**", "deploy/*.nix", "deploy/bastion/", "/deploy", "./deploy", "../deploy", ".", ""} {
		if of("deploy/flake.nix", p).Load() == nil {
			t.Errorf("%q was taken", p)
		}
	}
	if of().Load() == nil {
		t.Error("a check with no paths was taken")
	}
	q := of("deploy")
	for _, l := range []string{"3", "soon", "0s", "-1h"} {
		if q.C.ChecksIf[0].Timeout = l; q.Load() == nil {
			t.Errorf("%q was taken for a time", l)
		}
	}
	q.C.Timeout, q.C.ChecksIf[0].Timeout = time.Hour, "3h"
	if err := q.Load(); err != nil || q.C.limit("vm / test") != 3*time.Hour || q.C.limit("pr / check") != time.Hour {
		t.Errorf("%v: %s and %s", err, q.C.limit("vm / test"), q.C.limit("pr / check"))
	}
	if err := of("deploy/bastion", "deploy/flake.lock", ".forgejo/x").Load(); err != nil {
		t.Error(err)
	}
	for _, c := range []struct {
		g  Guard
		ok bool
	}{{Guard{"ann", []string{"deploy/keys", "prompts"}}, true}, {Guard{"ann", []string{"prompts/"}}, false}, {Guard{"ann", nil}, false}, {Guard{"", []string{"prompts"}}, false}} {
		if err := (&Queue{C: gates(Config{Guards: []Guard{c.g}}), File: t.TempDir() + "/none"}).Load(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.g, err)
		}
	}
}

// How long the branch must have stood where the two part, unless the configuration of a test says otherwise.
func TestTheMarginIsThere(t *testing.T) {
	if m := (Config{}).margin(); m < 6*time.Second || m > 12*time.Second {
		t.Errorf("%s: the forge takes up to 5 s to have a merge on the branch, and honest pushes come from 12 s on (design.md D13)", m)
	}
}
