package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// What a trial changes is what its own pull request brings, not what is ahead of it; a file moved
// away is a change where it was; and a path is a name, no pattern.
func TestChangesIsOfTheTrialsOwn(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() string { git("add", "-A"); git("commit", "-qm", "x"); return git("rev-parse", "HEAD") }
	git("init", "-q", "-b", "main")
	write("vault/a", "the same text, long enough to be seen as moved\n")
	write("other", "o\n")
	main := commit()
	branch := func(change func()) string { git("checkout", "-q", "--detach", main); change(); return commit() }
	into := branch(func() { write("vault/b", "b\n") })
	beside := branch(func() { write("vaults/b", "b\n"); write("other", "o2\n") })
	away := branch(func() { git("mv", "vault/a", "elsewhere") })

	g := &Git{Dir: dir, Name: "t", Email: "t@t"}
	ctx := context.Background()
	trial := func(on, head string) string {
		t.Helper()
		sha, _, conflict, err := g.Merge(ctx, on, head, "trial")
		if err != nil || conflict {
			t.Fatal(conflict, err)
		}
		return sha
	}
	first := trial(main, into)
	for _, c := range []struct {
		name, sha string
		paths     []string
		want      bool
	}{
		{"a file added in it", first, []string{"nothing", "vault"}, true},
		{"nothing at the path", first, []string{"other"}, false},
		{"one behind it, which changes others", trial(first, beside), []string{"vault"}, false},
		{"a file moved out of it", trial(main, away), []string{"vault"}, true},
		{"a pattern is no pattern", first, []string{"vau*"}, false},
	} {
		if got, err := g.Changes(ctx, c.sha, c.paths); err != nil || got != c.want {
			t.Errorf("%s: %v, %v", c.name, got, err)
		}
	}
	none := strings.Repeat("0", 39) + "1"
	if here, err := g.Has(ctx, first); !here || err != nil {
		t.Errorf("a commit that is there: %v, %v", here, err)
	}
	if here, err := g.Has(ctx, none); here || err != nil {
		t.Errorf("one that isn't: %v, %v", here, err)
	}
	ended, end := context.WithCancel(ctx)
	end()
	if _, err := g.Has(ended, first); err == nil {
		t.Error("stopped before it could say, it says")
	}
	if _, err := (&Git{Dir: t.TempDir()}).Has(ctx, first); err == nil {
		t.Error("with no repository there, it says")
	}
	if _, err := g.Changes(ctx, strings.Repeat("0", 40), []string{"vault"}); err == nil {
		t.Error("a commit that isn't there changes nothing, it says")
	}
}

// Only what git calls a conflict, or a pull request with no history in common, is a conflict: a
// repository that lost an object says nothing of the pull request.
func TestMergeTellsAConflictFromAFailure(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "f")
		git("commit", "-qm", "x")
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "-b", "main")
	base := commit("base\n")
	main := commit("main\n")
	git("checkout", "-q", "--detach", base)
	other := commit("other\n")
	blob := git("rev-parse", other+":f")
	git("checkout", "-q", "--orphan", "apart")
	apart := commit("apart\n")

	g := &Git{Dir: dir, Name: "t", Email: "t@t"}
	ctx := context.Background()
	for name, head := range map[string]string{"both change a file": other, "no history in common": apart} {
		if _, _, conflict, err := g.Merge(ctx, main, head, "trial"); !conflict || err != nil {
			t.Errorf("%s: conflict %v, %v", name, conflict, err)
		}
	}
	if err := os.Remove(filepath.Join(dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if _, _, conflict, err := g.Merge(ctx, main, other, "trial"); conflict || err == nil {
		t.Errorf("a lost object: conflict %v, %v", conflict, err)
	}
}
