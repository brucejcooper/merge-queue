package queue

import (
	"testing"
	"time"
)

// A path that can match nothing stops the queue at its start, rather than let in what it was to hold.
func TestAPathThatMatchesNothingIsRefused(t *testing.T) {
	of := func(paths ...string) *Queue {
		return &Queue{C: Config{ChecksIf: []CheckIf{{Check: "vm / test", Paths: paths}}}, File: t.TempDir() + "/none"}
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
		if err := (&Queue{C: Config{Guards: []Guard{c.g}}, File: t.TempDir() + "/none"}).Load(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.g, err)
		}
	}
}
