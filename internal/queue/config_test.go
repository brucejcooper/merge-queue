package queue

import "testing"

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
	if err := of("deploy/bastion", "deploy/flake.lock", ".forgejo/x").Load(); err != nil {
		t.Error(err)
	}
}
