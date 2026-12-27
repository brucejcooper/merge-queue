package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// Where two part is told by who is whose parent, and counts only where the branch itself has stood there.
func TestPartedIsWhereTheBranchStood(t *testing.T) {
	dir := t.TempDir()
	git := func(date string, args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	const day1, day2, day3, old = "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z", "2026-12-03T00:00:00Z", "2020-01-01T00:00:00Z"
	git(day1, "init", "-q")
	empty := git(day1, "write-tree")
	made := 0
	commit := func(date string, parents ...string) string {
		made++ // two of the same date and parents are two
		args := []string{"commit-tree", "-m", strconv.Itoa(made), empty}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		return git(date, args...)
	}
	root := commit(day1)
	other := commit(day2, root) // another change, in the branch since
	main := commit(day3, commit(day2, root, commit(old, root)), other)
	mine := commit(day2, root)
	for _, c := range []struct{ name, head, base, at string }{
		{"left alone", mine, root, day1},
		{"the branch taken in", commit(day3, mine, main), main, day3},
		{"the branch taken in, by commits dated 2020", commit(old, mine, commit(old, mine, main)), main, day3},
		{"another change that came in", commit(day3, mine, other), "", ""},
		{"the branch and another change, crossed", commit(day3, mine, git(day3, "rev-parse", main+"^1"), other), "", ""},
	} {
		base, at, err := (&Git{Dir: dir}).Parted(context.Background(), main, c.head)
		is := ""
		if !at.IsZero() {
			is = at.UTC().Format("2006-01-02T15:04:05Z")
		}
		if err != nil || base != c.base || is != c.at {
			t.Errorf("%s: %q %q %v", c.name, base, is, err)
		}
	}
	if base, _, err := (&Git{Dir: dir}).Parted(context.Background(), main, commit(day3)); err == nil {
		t.Errorf("nothing in common: %q", base)
	}
}

// A trial does the same to some files as an earlier commit did: by what git has of them, name and content, before and after.
func TestSameIsByNameAndContent(t *testing.T) {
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
	// on: these files are changed on a commit; "": gone; "->x": a link to x.
	on := func(at string, kv ...string) string {
		t.Helper()
		if at != "" {
			git("checkout", "-q", "--detach", at)
		}
		for i := 0; i < len(kv); i += 2 {
			p := filepath.Join(dir, kv[i])
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			err := os.RemoveAll(p)
			if to, link := strings.CutPrefix(kv[i+1], "->"); link {
				err = os.Symlink(to, p)
			} else if to != "" {
				err = os.WriteFile(p, []byte(to), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		git("add", "-A")
		git("commit", "-qm", "x", "--allow-empty")
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "-b", "main")
	root := on("", "kept/a", "1", "kept/b", "1", "code", "1", "line", "->code")
	g := &Git{Dir: dir, Name: "t", Email: "t@t"}
	ctx := context.Background()
	yes := []string{"kept/a", "2", "kept/z", "2", "code", "2"}
	approved, linked := on(root, yes...), on(root, "kept/a", "->../code")
	for name, c := range map[string]struct {
		main, head, yes string
		same            bool
	}{
		"as it was":                               {root, approved, approved, true},
		"more beside it":                          {root, on(approved, "code", "3", "keptby", "x"), approved, true},
		"main has more, of the folder too":        {on(root, "kept/b", "main's", "new", "x"), on(approved, "code", "3"), approved, true},
		"main has one of them by now":             {on(root, "kept/z", "2"), approved, approved, true},
		"main has another of one, the head too":   {on(root, "kept/a", "0"), on(on(root, "kept/a", "0"), yes...), approved, false},
		"main has one, which it takes out again":  {on(root, "kept/z", "2"), on(on(root, "kept/z", "2"), "kept/a", "2", "kept/z", ""), approved, false},
		"main has another of one, it leaves that": {on(root, "kept/z", "3"), on(on(root, "kept/z", "3"), "kept/a", "2"), approved, false},
		"another word":                            {root, on(approved, "kept/a", "3"), approved, false},
		"one more":                                {root, on(approved, "kept/c", "x"), approved, false},
		"one gone":                                {root, on(approved, "kept/b", ""), approved, false},
		"one not changed any more":                {root, on(approved, "kept/a", "1"), approved, false},
		"the last by another name, a space more":  {root, on(approved, "kept/z", "", "kept/z ", "2"), approved, false},
		"by another name, a line more":            {root, on(approved, "kept/z", "", "kept/z\n", "2"), approved, false},
		"a link":                                  {root, on(linked, "code", "3"), linked, false},
	} {
		sha, _, conflict, err := g.Merge(ctx, c.main, c.head, "trial")
		if err != nil || conflict {
			t.Fatal(name, conflict, err)
		}
		if same, err := g.Same(ctx, root, c.yes, sha, []string{"kept"}); err != nil || same != c.same {
			t.Errorf("%s: %v, %v", name, same, err)
		}
	}
	if _, err := g.Same(ctx, root, approved, strings.Repeat("0", 40), []string{"kept"}); err == nil {
		t.Error("a trial that isn't there does the same, it says")
	}
}
