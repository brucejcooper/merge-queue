// Package gitx makes the queue's trial commits with git: a repository of its own for each
// queue, where main and the pull requests' heads are fetched, merged with merge-tree (no
// working tree), and the result pushed to a branch of the trials account's fork.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Git is one queue's repository.
type Git struct {
	Dir   string // its own bare repository
	Base  string // the repository's clone URL
	Fork  string // the fork's clone URL, where trial branches go
	Token string // sent as the Authorization header to both
	Name  string // the trial commits' author and committer
	Email string
}

// Without the commit graph: with it an older git goes by commits' dates too, which whoever makes one writes.
func (g *Git) run(ctx context.Context, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", g.Dir, "-c", "core.commitGraph=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "HOME="+g.Dir)
	if g.Token != "" {
		cmd.Env = append(cmd.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: token "+g.Token)
	}
	cmd.Env = append(cmd.Env, env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func (g *Git) init(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(g.Dir, "HEAD")); err == nil {
		return nil
	}
	if err := os.MkdirAll(g.Dir, 0o700); err != nil {
		return err
	}
	_, err := g.run(ctx, nil, "init", "-q", "--bare")
	return err
}

// Fetch brings the branch and the named pull requests' heads. One that the forge has no head of is passed over (a pattern
// that matches nothing is no error to git): asked for by name it would fail the whole fetch, for ever.
func (g *Git) Fetch(ctx context.Context, branch string, pulls ...int64) error {
	if err := g.init(ctx); err != nil {
		return err
	}
	args := []string{"fetch", "-q", "--no-tags", "--force", g.Base, "+refs/heads/" + branch + ":refs/mq/base/" + branch}
	for _, n := range pulls {
		args = append(args, fmt.Sprintf("+refs/pull/%d/head*:refs/mq/pr/%d*", n, n))
	}
	_, err := g.run(ctx, nil, args...)
	return err
}

// exit is the status that git ended with, or -1 where it didn't end by itself or didn't run.
func exit(err error) int {
	var e *exec.ExitError
	if errors.As(err, &e) {
		return e.ExitCode()
	}
	return -1
}

// Has: the commit is here. An error is that git couldn't say (it was stopped, its directory can't be
// read), which is never a no: on a no the queue throws trials away.
func (g *Git) Has(ctx context.Context, sha string) (bool, error) {
	_, err := g.run(ctx, nil, "rev-parse", "-q", "--verify", sha+"^{commit}")
	if exit(err) == 1 && ctx.Err() == nil {
		return false, nil
	}
	return err == nil, err
}

// Tree is a commit's tree.
func (g *Git) Tree(ctx context.Context, sha string) (string, error) {
	return g.run(ctx, nil, "rev-parse", sha+"^{tree}")
}

// Merge makes the commit that merges head into on, as the forge's merge would: a merge commit
// whose parents are on and head. conflict: they don't merge cleanly (no commit).
func (g *Git) Merge(ctx context.Context, on, head, message string) (sha, tree string, conflict bool, err error) {
	out, err := g.run(ctx, nil, "merge-tree", "--write-tree", "--no-messages", on, head)
	if err != nil {
		// 1 is a conflict. Any other failure (a full disk, an object lost from here) says nothing
		// of the pull request, but for one that shares no history with the branch, which git
		// refuses with 128: merge-base says which, by its 1.
		if exit(err) == 1 {
			return "", "", true, nil
		}
		if _, berr := g.run(ctx, nil, "merge-base", on, head); exit(berr) == 1 {
			return "", "", true, nil
		}
		return "", "", false, err
	}
	tree = strings.SplitN(out, "\n", 2)[0]
	now := time.Now().UTC().Format(time.RFC3339)
	env := []string{"GIT_AUTHOR_NAME=" + g.Name, "GIT_AUTHOR_EMAIL=" + g.Email, "GIT_COMMITTER_NAME=" + g.Name, "GIT_COMMITTER_EMAIL=" + g.Email,
		"GIT_AUTHOR_DATE=" + now, "GIT_COMMITTER_DATE=" + now}
	sha, err = g.run(ctx, env, "commit-tree", tree, "-p", on, "-p", head, "-m", message)
	return sha, tree, false, err
}

// Changes: what a trial (Merge's commit) brings to the one it was made on differs at one of the
// paths, each a file or a directory, taken as it is written. A file moved away counts as changed.
func (g *Git) Changes(ctx context.Context, sha string, paths []string) (bool, error) {
	d, err := g.differ(ctx, sha+"^1", sha, paths)
	return len(d) > 0, err
}

// differ is what differs at the paths: of each file, its mode and hash before and after.
func (g *Git) differ(ctx context.Context, from, to string, paths []string) (map[string]string, error) {
	args := []string{"diff", "--raw", "-z", "--no-abbrev", "--no-renames", from, to, "--"}
	out, err := g.run(ctx, []string{"GIT_LITERAL_PATHSPECS=1"}, append(args, paths...)...)
	if err != nil {
		return nil, err
	}
	// ":<mode before> <mode after> <hash before> <hash after> <how>", then the path as it is, each ended by a NUL.
	d, f := map[string]string{}, strings.Split(out, "\x00")
	for i := 0; i+1 < len(f); i += 2 {
		d[f[i+1]] = f[i]
	}
	return d, nil
}

// Same: a trial does to the files at the paths what a commit did that parted from the branch at base, and nothing else. Each that
// the trial changes goes from the same content to the same as in the commit; and each other that the commit changed is in the
// branch already as the commit has it. Never where the trial makes one a link, or anything but a file: what that leads to is content too.
func (g *Git) Same(ctx context.Context, base, commit, sha string, paths []string) (bool, error) {
	was, err := g.differ(ctx, base, commit, paths)
	if err != nil {
		return false, err
	}
	is, err := g.differ(ctx, sha+"^1", sha, paths)
	if err != nil {
		return false, err
	}
	for path, how := range is {
		if was[path] != how || !slices.Contains([]string{"100644", "100755", "000000"}, strings.Fields(how)[1]) {
			return false, nil
		}
		delete(was, path)
	}
	if len(was) == 0 {
		return true, nil
	}
	other, err := g.differ(ctx, commit, sha, slices.Collect(maps.Keys(was)))
	return len(other) == 0, err
}

// Bring has a commit here, where the forge has it still: one that a forced push took out of its pull request was never
// fetched, if no look came between.
func (g *Git) Bring(ctx context.Context, sha string) (bool, error) {
	if here, err := g.Has(ctx, sha); here || err != nil {
		return here, err
	}
	if _, err := g.run(ctx, nil, "fetch", "-q", "--no-tags", g.Base, sha); err != nil && ctx.Err() != nil {
		return false, err
	}
	return g.Has(ctx, sha)
}

// Parted is where head parted from the branch at on, and that commit's date: their one merge base, when it is a
// commit that the branch itself has stood at (on its line of first parents). Base is "" where there are several, or
// the one came in with another branch.
func (g *Git) Parted(ctx context.Context, on, head string) (base string, at time.Time, err error) {
	bases, err := g.run(ctx, nil, "merge-base", "--all", on, head)
	if err != nil {
		return "", time.Time{}, err
	}
	line, err := g.run(ctx, nil, "rev-list", "--first-parent", on)
	if err != nil || !slices.Contains(strings.Fields(line), bases) { // of several, no one line is all of them
		return "", time.Time{}, err
	}
	date, err := g.run(ctx, nil, "show", "-s", "--format=%cI", bases)
	if err != nil {
		return "", time.Time{}, err
	}
	at, err = time.Parse(time.RFC3339, date)
	return bases, at, err
}

// Push puts a commit at a branch of the fork, whatever was there.
func (g *Git) Push(ctx context.Context, sha, branch string) error {
	_, err := g.run(ctx, nil, "push", "-q", "--force", g.Fork, sha+":refs/heads/"+branch)
	return err
}

// Delete removes a branch of the fork.
func (g *Git) Delete(ctx context.Context, branch string) error {
	_, err := g.run(ctx, nil, "push", "-q", g.Fork, ":refs/heads/"+branch)
	return err
}

// PullHead is where a fetched pull request's head is kept.
func PullHead(n int64) string { return fmt.Sprintf("refs/mq/pr/%d", n) }

// Rev is the commit a ref names.
func (g *Git) Rev(ctx context.Context, ref string) (string, error) {
	return g.run(ctx, nil, "rev-parse", "--verify", ref+"^{commit}")
}
