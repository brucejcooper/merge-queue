package queue

// The queue against a real Forgejo (the same release as the real forge), with made-up
// accounts: tests/forge.sh starts it, and its JSON (url, tokens) is named by MQ_FORGE_JSON.
// Skipped without it (tests/check.sh then fails). Actions are off there, so the
// repository's check is stood in for: a trial whose tree holds FAIL fails, one holding SILENT
// gives no result, anything else passes; set by bruce as "pr / check (pull_request_target)".

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"git.8bitcloud.com/bruce/merge-queue/internal/forge"
	"git.8bitcloud.com/bruce/merge-queue/internal/gitx"
)

const checkCtx = "pr / check (pull_request_target)"

// vaultCtx is a check that only a pull request which changes vault/ or lock needs.
const vaultCtx = "vault / test (pull_request_target)"

type fx struct {
	t    *testing.T
	url  string
	tok  map[string]string
	repo string // bruce/<name>
	name string
	as   map[string]*forge.Forgejo
	q    *Queue
	file string
	late map[int64]bool // the check of these gives no result yet
	also string         // the state the check of vault/ comes to, on every trial; empty: it is never seen
}

func newFx(t *testing.T) *fx {
	path := os.Getenv("MQ_FORGE_JSON")
	if path == "" {
		t.Skip("MQ_FORGE_JSON not set: no throwaway forge")
	}
	t.Parallel() // each has a repository of its own, and mostly waits for the forge
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var j struct {
		URL    string            `json:"url"`
		Tokens map[string]string `json:"tokens"`
	}
	json.Unmarshal(b, &j)
	x := &fx{t: t, url: j.URL, tok: j.Tokens, as: map[string]*forge.Forgejo{}}
	for u, tk := range j.Tokens {
		x.as[u] = &forge.Forgejo{URL: j.URL, Token: tk}
	}
	x.name = fmt.Sprintf("mq%d", rand.Intn(1e9))
	x.repo = "bruce/" + x.name
	x.raw("bruce", "POST", "/user/repos", map[string]any{"name": x.name, "auto_init": true, "default_branch": "main", "readme": "Default"}, nil)
	for u, perm := range map[string]string{"aae-dev": "read", "aae-review": "read", "aae-merge": "write", "ann": "write", account: "write", trials: "read"} {
		x.raw("bruce", "PUT", "/repos/"+x.repo+"/collaborators/"+u, map[string]string{"permission": perm}, nil)
	}
	x.raw("bruce", "POST", "/repos/"+x.repo+"/branch_protections", map[string]any{
		"rule_name": "main", "enable_push": false, "required_approvals": 1, "enable_approvals_whitelist": true,
		"approvals_whitelist_username": []string{"aae-review", "ann"}, "dismiss_stale_approvals": true,
		"enable_merge_whitelist": true, "merge_whitelist_usernames": []string{"aae-merge", "ann", "bruce"},
		"enable_status_check": true, "status_check_contexts": []string{"merge-queue"}, "apply_to_admins": true}, nil)
	x.raw("aae-dev", "POST", "/repos/"+x.repo+"/forks", map[string]any{}, nil)
	x.raw(trials, "POST", "/repos/"+x.repo+"/forks", map[string]any{}, nil)
	x.file = t.TempDir() + "/state.json"
	x.q = x.queue(t.TempDir())
	return x
}

// trials is the account whose fork holds the trials and whose check pull requests they are: one
// that only reads the repository (design.md D7).
const trials = "merge-queue-trials"

// account is the queue's own, with the rights it has on the real forge: it writes, and is not
// among those who may merge. Run as one that may, a test shows what the queue can't do.
const account = "merge-queue"

func (x *fx) queue(cache string) *Queue {
	c := Config{Repo: x.repo, Branch: "main", ForkOwner: trials, Checks: []string{checkCtx},
		ChecksIf: []CheckIf{{Check: vaultCtx, Paths: []string{"vault", "lock"}}}, Approvers: []string{"aae-review", "ann"},
		Guards:    []Guard{{By: "ann", Paths: []string{"keys", "kept"}}},
		Margin:    -time.Nanosecond, // a test branches in the very second of the commit that it starts from
		Timeout:   time.Hour,        // a test that isn't about it never meets it, however busy the machine
		Approvals: 1, AtOnce: 2, Context: "merge-queue", Tell: "bruce"}
	g := &gitx.Git{Dir: cache, Token: x.tok[trials], Name: "merge-queue", Email: "mq@localhost",
		Base: x.url + "/" + x.repo + ".git", Fork: x.url + "/" + trials + "/" + x.name + ".git"}
	q := &Queue{C: c, F: x.as[account], T: x.as[trials], G: g, File: x.file, Log: testLogger(x.t)}
	if err := q.Load(); err != nil {
		x.t.Fatal(err)
	}
	return q
}

func (x *fx) raw(who, method, path string, in, out any) {
	x.t.Helper()
	f := x.as[who]
	if err := f.Raw(context.Background(), method, path, in, out); err != nil {
		x.t.Fatalf("%s %s %s: %v", who, method, path, err)
	}
}

// pr opens a pull request from aae-dev's fork that writes files, approved by the reviewer and
// asked to merge by ann (who stands for Bruce).
func (x *fx) pr(branch string, files map[string]string, schedule bool) int64 {
	x.t.Helper()
	first := true
	for name, content := range files {
		body := map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(content)), "message": "add " + name}
		if first {
			body["branch"], body["new_branch"] = "main", branch
		} else {
			body["branch"] = branch
		}
		first = false
		x.raw("aae-dev", "POST", "/repos/aae-dev/"+x.name+"/contents/"+name, body, nil)
	}
	var p struct {
		Number int64 `json:"number"`
	}
	x.raw("aae-dev", "POST", "/repos/"+x.repo+"/pulls", map[string]string{"head": "aae-dev:" + branch, "base": "main", "title": branch}, &p)
	x.raw("aae-review", "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", x.repo, p.Number), map[string]string{"event": "APPROVED", "body": "ok"}, nil)
	if schedule {
		x.schedule(p.Number)
	}
	return p.Number
}

func (x *fx) schedule(n int64) { x.t.Helper(); x.scheduleAs("ann", n) }

func (x *fx) scheduleAs(who string, n int64) {
	x.t.Helper()
	time.Sleep(1100 * time.Millisecond) // the timeline's order is by the second
	if err := x.ask(who, n); err != nil {
		x.t.Fatalf("%s asks for the merge of #%d: %v", who, n, err)
	}
}

// ask asks for a merge when checks succeed. While the forge still works out whether the pull
// request merges (just opened, pushed, or pointed at another branch) it answers "try again later".
func (x *fx) ask(who string, n int64) error { return x.merge(who, n, "merge_when_checks_succeed") }

// past merges one past the queue, as an administrator of the forge may.
func (x *fx) past(n int64) {
	x.t.Helper()
	if err := x.merge("bruce", n, "force_merge"); err != nil {
		x.t.Fatalf("#%d past the queue: %v", n, err)
	}
}

func (x *fx) merge(who string, n int64, how string) error {
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		err := x.as[who].Raw(context.Background(), "POST", fmt.Sprintf("/repos/%s/pulls/%d/merge", x.repo, n), map[string]any{"Do": "merge", how: true}, nil)
		if err == nil || !strings.Contains(err.Error(), "try again later") || time.Now().After(end) {
			return err
		}
	}
}

// again asks for a merge whose old request the forge still keeps, as AAE's boundary does: the
// forge refuses a second one (409), so the merging account cancels the old one, whoever made it,
// and asks anew.
func (x *fx) again(n int64) {
	x.t.Helper()
	path := fmt.Sprintf("/repos/%s/pulls/%d/merge", x.repo, n)
	err := x.ask("aae-merge", n)
	if forge.Code(err) != http.StatusConflict || !strings.Contains(err.Error(), "already scheduled to auto merge") {
		x.t.Fatalf("asked again over the old request: %v", err)
	}
	x.raw("aae-merge", "DELETE", path, nil, nil)
	x.scheduleAs("aae-merge", n)
}

// push adds a commit to a pull request's branch.
func (x *fx) push(n int64, branch, name, content string) {
	x.t.Helper()
	x.raw("aae-dev", "POST", "/repos/aae-dev/"+x.name+"/contents/"+name,
		map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(content)), "message": "add " + name, "branch": branch}, nil)
	x.pushed(n)
}

// pushed waits for the forge to have taken the newest push in: the timeline names its commit
// (opening a pull request is a push there too), and whether it merges is worked out (until then
// a merge is answered "try again later").
func (x *fx) pushed(n int64) {
	x.t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		var evs []struct {
			Type string `json:"type"`
			Body string `json:"body"`
		}
		var p struct {
			Mergeable bool `json:"mergeable"`
			Head      struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		x.raw("bruce", "GET", fmt.Sprintf("/repos/%s/issues/%d/timeline", x.repo, n), nil, &evs)
		x.raw("bruce", "GET", fmt.Sprintf("/repos/%s/pulls/%d", x.repo, n), nil, &p)
		for _, e := range evs {
			if e.Type == "pull_push" && strings.Contains(e.Body, p.Head.SHA) && p.Mergeable {
				return
			}
		}
	}
	x.t.Fatalf("#%d: the forge never took the push in", n)
}

func (x *fx) approve(n int64) {
	x.t.Helper()
	x.raw("aae-review", "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", x.repo, n), map[string]string{"event": "APPROVED", "body": "ok"}, nil)
}

// staysOut: a few looks at it, approved, don't take it in.
func (x *fx) staysOut(n int64) {
	x.t.Helper()
	p := x.pull(n)
	rs, err := x.q.F.Reviews(context.Background(), x.repo, n)
	if ok, against := x.q.C.weigh(rs, p.Head); err != nil || !ok || len(against) > 0 {
		x.t.Fatalf("#%d isn't approved at %s (%v, %v): that it stays out would show nothing", n, p.Head, against, err)
	}
	for range 3 {
		if err := x.q.Tick(context.Background()); err != nil {
			x.t.Fatal(err)
		}
		if e, in := x.entry(n); in {
			x.t.Fatalf("#%d joined, and nobody asked for the merge of %s: %+v", n, p.Head, e)
		}
	}
}

// ci stands in for the repository's check on each open check pull request.
func (x *fx) ci() {
	ctx := context.Background()
	ps, err := x.as["bruce"].OpenPulls(ctx, x.repo, "main")
	if err != nil {
		x.t.Fatal(err)
	}
	for _, p := range ps {
		if !strings.HasPrefix(p.Title, "merge-queue check of") {
			continue
		}
		var of int64
		if fmt.Sscanf(p.Title, "merge-queue check of #%d", &of); x.late[of] {
			continue
		}
		// A trial pushed again reaches the repository a moment later: until then it seems to hold no file.
		if err := x.as["bruce"].Raw(ctx, "GET", fmt.Sprintf("/repos/%s/git/commits/%s", x.repo, p.Head), nil, nil); err != nil {
			x.t.Logf("#%d's check waits: its commit isn't there yet: %v", of, err)
			continue
		}
		st, _ := x.as["bruce"].Statuses(ctx, x.repo, p.Head)
		if _, done := st[vaultCtx]; !done && x.also != "" {
			if err := x.as["bruce"].SetStatus(ctx, x.repo, p.Head, forge.Status{Context: vaultCtx, State: x.also, Description: "stand-in"}); err != nil && forge.Code(err) != http.StatusNotFound {
				x.t.Fatal(err)
			}
		}
		if _, done := st[checkCtx]; done {
			continue
		}
		state := "success"
		if x.has(p.Head, "SILENT") {
			continue
		}
		if x.has(p.Head, "FAIL") {
			state = "failure"
		}
		if err := x.as["bruce"].SetStatus(ctx, x.repo, p.Head, forge.Status{Context: checkCtx, State: state, Description: "stand-in"}); err != nil && forge.Code(err) != http.StatusNotFound {
			x.t.Fatal(err) // not found: its branch was pushed again meanwhile
		}
	}
}

func (x *fx) has(sha, name string) bool {
	err := x.as["bruce"].Raw(context.Background(), "GET", fmt.Sprintf("/repos/%s/contents/%s?ref=%s", x.repo, name, sha), nil, nil)
	return err == nil
}

// until ticks the queue, the stand-in check between, until cond holds.
func (x *fx) until(what string, cond func() bool) {
	x.t.Helper()
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); {
		if err := x.q.Tick(context.Background()); err != nil {
			x.t.Logf("tick: %v", err)
		}
		if cond() {
			return
		}
		x.ci()
		time.Sleep(time.Second)
	}
	s, _ := x.q.Snapshot()
	x.t.Fatalf("never: %s; queue %+v", what, s)
}

func (x *fx) pull(n int64) forge.Pull {
	p, err := x.as["bruce"].Pull(context.Background(), x.repo, n)
	if err != nil {
		x.t.Fatal(err)
	}
	return p
}

func (x *fx) gone(n int64) (Gone, bool) {
	s, _ := x.q.Snapshot()
	for i := len(s.Gone) - 1; i >= 0; i-- {
		if s.Gone[i].Number == n {
			return s.Gone[i], true
		}
	}
	return Gone{}, false
}

func (x *fx) entry(n int64) (Entry, bool) {
	s, _ := x.q.Snapshot()
	for _, e := range s.Entries {
		if e.Number == n {
			return e, true
		}
	}
	return Entry{}, false
}

// logged keeps what the queue says.
func (x *fx) logged() *strings.Builder {
	var b strings.Builder
	x.q.Log = log.New(&b, "", 0)
	return &b
}

func (x *fx) comments(n int64) string {
	var cs []struct {
		Body string `json:"body"`
	}
	x.raw("bruce", "GET", fmt.Sprintf("/repos/%s/issues/%d/comments", x.repo, n), nil, &cs)
	var all []string
	for _, c := range cs {
		all = append(all, c.Body)
	}
	return strings.Join(all, "\n---\n")
}

type tlog struct{ t *testing.T }

func (l tlog) Write(b []byte) (int, error) { l.t.Log(strings.TrimSpace(string(b))); return len(b), nil }

func testLogger(t *testing.T) *log.Logger { return log.New(tlog{t}, "", 0) }

func TestOneMergesByItselfWithTheCheckedTree(t *testing.T) {
	x := newFx(t)
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	x.until("#a merged", func() bool { return x.pull(a).Merged })
	x.until("#a seen merged", func() bool { _, ok := x.gone(a); return ok })
	g, _ := x.gone(a)
	p := x.pull(a)
	if g.Result != "merged" || g.Merge != p.MergeCommit {
		t.Fatalf("gone %+v, pull %+v", g, p)
	}
	s, _ := x.q.Snapshot()
	if s.Main != p.MergeCommit {
		t.Fatalf("the queue is on %s, not the merge %s (its tree differed?)", s.Main, p.MergeCommit)
	}
	if !strings.Contains(x.comments(a), "Merged by the merge queue") {
		t.Fatalf("no word of it on the pull request: %s", x.comments(a))
	}
	// Its check was a pull request of the trials' account, which only reads the repository.
	var ps []struct {
		Title string `json:"title"`
		User  struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	x.raw("bruce", "GET", "/repos/"+x.repo+"/pulls?state=all&limit=50", nil, &ps)
	var perm struct {
		Permission string `json:"permission"`
	}
	x.raw("bruce", "GET", "/repos/"+x.repo+"/collaborators/"+trials+"/permission", nil, &perm)
	seen := false
	for _, c := range ps {
		if strings.HasPrefix(c.Title, fmt.Sprintf("merge-queue check of #%d", a)) {
			seen = true
			if c.User.Login != trials || perm.Permission != "read" {
				t.Fatalf("the check's pull request is %s's (%s on the repository), not a reader's", c.User.Login, perm.Permission)
			}
		}
	}
	if !seen {
		t.Fatalf("no check pull request: %+v", ps)
	}
}

func TestOneThatFailsLeavesWithTheOutput(t *testing.T) {
	x := newFx(t)
	f := x.pr("f", map[string]string{"FAIL": "x\n"}, true)
	x.until("#f gone", func() bool { _, ok := x.gone(f); return ok })
	if g, _ := x.gone(f); g.Result != "failed" {
		t.Fatalf("%+v", g)
	}
	st, _ := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(f).Head)
	if st["merge-queue"].State != "failure" || x.pull(f).Merged {
		t.Fatalf("status %+v, merged %v", st["merge-queue"], x.pull(f).Merged)
	}
	if !strings.Contains(x.comments(f), "Left the merge queue: its check failed") {
		t.Fatalf("comments: %s", x.comments(f))
	}
	// It doesn't come back by itself, but does when asked again, the same commit too.
	x.staysOut(f)
	x.again(f)
	x.q.Tick(context.Background())
	if e, in := x.entry(f); !in || e.By != "aae-merge" {
		t.Fatalf("asked again, it didn't join: %+v", e)
	}
}

// The forge keeps a request to merge through a failed check and a push. It was made for the
// commit that failed: the mend, approved, joins only when its own merge is asked for, which AAE
// does once its merge judge has let that commit go (#494, 2026-12-22, joined five minutes before).
func TestAMendJoinsOnlyWhenItsOwnMergeIsAskedFor(t *testing.T) {
	x := newFx(t)
	m := x.pr("m", map[string]string{"FAIL": "x\n", "m.txt": "m\n"}, true) // asked for by ann
	x.until("#m failed", func() bool { _, ok := x.gone(m); return ok })
	var f struct {
		SHA string `json:"sha"`
	}
	x.raw("aae-dev", "GET", "/repos/aae-dev/"+x.name+"/contents/FAIL?ref=m", nil, &f)
	x.raw("aae-dev", "DELETE", "/repos/aae-dev/"+x.name+"/contents/FAIL", map[string]string{"sha": f.SHA, "branch": "m", "message": "mended"}, nil)
	x.pushed(m)
	x.approve(m)
	x.staysOut(m)
	x.again(m)
	x.until("#m merged", func() bool { return x.pull(m).Merged })
}

// The push is seen however long the timeline is, and whatever of it the forge leaves out of its
// answer after taking a page of it: here a whole page's worth of inline review comments.
func TestAPushIsSeenInALongTimeline(t *testing.T) {
	x := newFx(t)
	l := x.pr("l", map[string]string{"FAIL": "x\n", "l.txt": "l\n"}, true)
	x.until("#l failed", func() bool { _, ok := x.gone(l); return ok })
	var inline []map[string]any
	for i := range 120 {
		inline = append(inline, map[string]any{"path": "l.txt", "new_position": 1, "body": fmt.Sprint("inline ", i)})
	}
	x.raw("ann", "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", x.repo, l), map[string]any{"event": "COMMENT", "body": "see inline", "comments": inline}, nil)
	x.push(l, "l", "more.txt", "more\n")
	x.approve(l)
	var page []any
	x.raw(account, "GET", fmt.Sprintf("/repos/%s/issues/%d/timeline?limit=50&page=2", x.repo, l), nil, &page)
	if len(page) != 0 {
		t.Fatalf("page 2 of its timeline has %d events: the forge hides nothing here, and this shows nothing", len(page))
	}
	x.staysOut(l)
	x.again(l)
	x.q.Tick(context.Background())
	if _, in := x.entry(l); !in {
		t.Fatal("asked again, it didn't join")
	}
}

// Closed and opened again, it is asked for again; and it is sent back then, as what the forge showed of it since isn't noted.
func TestClosingEndsItsRequest(t *testing.T) {
	x := newFx(t)
	c := x.pr("c", map[string]string{"c.txt": "c\n"}, true)
	path := fmt.Sprintf("/repos/%s/pulls/%d", x.repo, c)
	x.raw("aae-dev", "PATCH", path, map[string]string{"state": "closed"}, nil)
	x.raw("aae-dev", "PATCH", path, map[string]string{"state": "open"}, nil)
	x.staysOut(c)
	x.again(c)
	x.sent(c)
	if said := x.comments(c); !strings.Contains(said, "It was closed for a time") || !strings.Contains(said, "open another pull request from it") {
		t.Fatal(said)
	}
}

// One pushed to while it is in the queue leaves, and its request with it.
func TestAPushInTheQueueEndsItsRequest(t *testing.T) {
	x := newFx(t)
	p := x.pr("p", map[string]string{"SILENT": "x\n"}, true)
	x.until("#p in", func() bool { _, ok := x.entry(p); return ok })
	x.push(p, "p", "more.txt", "more\n")
	x.until("#p out", func() bool { _, ok := x.gone(p); return ok })
	if err := x.q.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(p).Head) // said where whoever pushed looks: on the new commit
	if s := st["merge-queue"]; err != nil || s.State != "pending" || !strings.Contains(s.Description, "approve this commit, cancel the auto merge and ask for it again") {
		t.Fatalf("its new commit's status: %+v (%v)", s, err)
	}
	x.approve(p)
	x.staysOut(p)
	x.again(p)
	x.until("#p in again", func() bool { _, ok := x.entry(p); return ok })
}

// A merge asked for into another branch isn't asked for into this one.
func TestARequestIntoAnotherBranchIsntOneIntoThis(t *testing.T) {
	x := newFx(t)
	x.raw("bruce", "POST", "/repos/"+x.repo+"/branches", map[string]string{"new_branch_name": "side", "old_branch_name": "main"}, nil)
	x.raw("bruce", "POST", "/repos/"+x.repo+"/branch_protections", map[string]any{"rule_name": "side", "enable_status_check": true, "status_check_contexts": []string{"never"}}, nil)
	n := x.pr("s", map[string]string{"s.txt": "s\n"}, false)
	path := fmt.Sprintf("/repos/%s/pulls/%d", x.repo, n)
	x.raw("aae-dev", "PATCH", path, map[string]string{"base": "side"}, nil)
	x.schedule(n)
	time.Sleep(1100 * time.Millisecond)
	x.raw("aae-dev", "PATCH", path, map[string]string{"base": "main"}, nil)
	x.staysOut(n)
	x.again(n)
	x.q.Tick(context.Background())
	if _, in := x.entry(n); !in {
		t.Fatal("asked for into main, it didn't join")
	}
}

func TestTwoAtOnceBothGoInEachByItself(t *testing.T) {
	x := newFx(t)
	b := x.pr("b", map[string]string{"b.txt": "b\n"}, true)
	c := x.pr("c", map[string]string{"c.txt": "c\n"}, true)
	x.until("both checked at once", func() bool {
		eb, ok1 := x.entry(b)
		ec, ok2 := x.entry(c)
		return ok1 && ok2 && eb.Trial != "" && ec.Trial != ""
	})
	ec, _ := x.entry(c)
	x.until("both merged", func() bool { return x.pull(b).Merged && x.pull(c).Merged })
	x.until("both seen", func() bool { _, ok := x.gone(c); return ok })
	pb, pc := x.pull(b), x.pull(c)
	if pb.MergeCommit == pc.MergeCommit {
		t.Fatal("one merge stands for both")
	}
	gb, _ := x.gone(b)
	gc, _ := x.gone(c)
	if !gb.At.Before(gc.At) && !gb.At.Equal(gc.At) {
		t.Fatalf("#%d went in before #%d ahead of it", c, b)
	}
	// c's check was of b's trial with c: not made again when b went in.
	var cs []string
	s, _ := x.q.Snapshot()
	for _, g := range s.Gone {
		cs = append(cs, fmt.Sprint(g.Number, g.Result))
	}
	if gc.Result != "merged" || ec.OnTree == "" {
		t.Fatalf("%v %+v", cs, ec)
	}
}

func TestTheFirstFailsWhileTheSecondIsChecked(t *testing.T) {
	x := newFx(t)
	d := x.pr("d", map[string]string{"FAIL": "d\n"}, true)
	e := x.pr("e", map[string]string{"e.txt": "e\n"}, true)
	x.until("e checked with d in", func() bool { ee, ok := x.entry(e); _, dg := x.gone(d); return ok && ee.Trial != "" && !dg })
	first, _ := x.entry(e)
	x.until("e merged", func() bool { return x.pull(e).Merged })
	if x.pull(d).Merged {
		t.Fatal("d merged")
	}
	x.until("e seen merged", func() bool { _, ok := x.gone(e); return ok })
	if x.has(x.pull(e).MergeCommit, "FAIL") {
		t.Fatal("d's change went in with e")
	}
	_ = first
}

// logged is a forge that has a log for each failed check (Actions are off on the throwaway one).
type logged struct{ Forge }

func (l logged) FailureLog(ctx context.Context, repo, sha string) (string, error) {
	return "--- FAIL: the log of " + sha, nil
}

// unlogged is a forge that can't give a failed check's log.
type unlogged struct{ Forge }

func (l unlogged) FailureLog(ctx context.Context, repo, sha string) (string, error) {
	return "", fmt.Errorf("GET /repos/%s/actions/runs/1/jobs: 404 ```not found```", repo)
}

// A failed check whose log can't be read is said so on the pull request, not left out (AAE's
// t-2489: it never once had its log, and nothing said why).
func TestAFailureWhoseLogCantBeReadSaysSo(t *testing.T) {
	x := newFx(t)
	x.q.F = unlogged{x.as[account]}
	a := x.pr("a", map[string]string{"FAIL": "a\n"}, true)
	x.until("#a failed", func() bool { g, ok := x.gone(a); return ok && g.Result == "failed" })
	want := "Its log couldn't be read:\n\n````\nGET /repos/" + x.repo + "/actions/runs/1/jobs: 404 ```not found```\n````\n"
	if c := x.comments(a); !strings.Contains(c, want) || strings.Contains(c, "What the log says") {
		t.Fatalf("comments: %s", c)
	}
}

// held is until n, checked and found wrong, is kept in its place, saying so on the pull request.
func (x *fx) held(n int64, why string) Entry {
	x.t.Helper()
	x.until("held: "+why, func() bool { e, ok := x.entry(n); return ok && strings.HasPrefix(e.Held, why) })
	for range 3 { // and it stays so
		if err := x.q.Tick(context.Background()); err != nil {
			x.t.Fatal(err)
		}
	}
	e, ok := x.entry(n)
	st, _ := x.as["bruce"].Statuses(context.Background(), x.repo, e.Head)
	if s := st["merge-queue"]; !ok || s.State != "pending" || !strings.Contains(s.Description, "1 ahead: "+why) || !strings.Contains(s.Description, "counts only if those ahead pass") {
		x.t.Fatalf("#%d in the queue: %v, its status %+v", n, ok, s)
	}
	if c := x.comments(n); c != "" {
		x.t.Fatalf("#%d told of a failure that may not be its own: %s", n, c)
	}
	return e
}

// The second's check, of the first with it, fails before the first's own does (2026-12-23, AAE's
// #736 behind #692): the fault is the first's, which leaves, and the second is checked without it.
func TestTheSecondFailsBeforeTheFirstWhoseFaultItIs(t *testing.T) {
	x := newFx(t)
	a := x.pr("a", map[string]string{"FAIL": "a\n"}, true)
	b := x.pr("b", map[string]string{"b.txt": "b\n"}, true)
	x.late = map[int64]bool{a: true}
	was := x.held(b, "its check failed")
	// A restart forgets nothing of it.
	x.q = x.queue(t.TempDir())
	if e, _ := x.entry(b); e.Held == "" || e.Trial != was.Trial {
		t.Fatalf("after a restart: %+v", e)
	}
	x.late = nil
	x.until("#a failed", func() bool { g, ok := x.gone(a); return ok && g.Result == "failed" })
	x.until("#b checked again", func() bool { e, ok := x.entry(b); return ok && e.Trial != "" && e.Trial != was.Trial })
	if e, _ := x.entry(b); e.Held != "" || e.Joined != was.Joined || x.has(e.Trial, "FAIL") {
		t.Fatalf("checked again, but not without #%d, or not in its place: %+v", a, e)
	}
	x.until("#b merged", func() bool { return x.pull(b).Merged })
	if x.pull(a).Merged || strings.Contains(x.comments(b), "Left the merge queue") {
		t.Fatalf("#a merged, or #b left: %s", x.comments(b))
	}
}

// The second's check fails before the first's passes: the fault is the second's, and it leaves then,
// with its log.
func TestTheSecondFailsBeforeTheFirstPasses(t *testing.T) {
	x := newFx(t)
	x.q.F = logged{x.as[account]}
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	b := x.pr("b", map[string]string{"FAIL": "b\n"}, true)
	x.late = map[int64]bool{a: true}
	was := x.held(b, "its check failed")
	x.late = nil
	x.until("#b failed", func() bool { g, ok := x.gone(b); return ok && g.Result == "failed" })
	st, _ := x.as["bruce"].Statuses(context.Background(), x.repo, was.Head)
	if c := x.comments(b); st["merge-queue"].State != "failure" || !strings.Contains(c, "Left the merge queue: its check failed") || !strings.Contains(c, "the log of "+was.Trial) {
		t.Fatalf("status %+v, comments: %s", st["merge-queue"], c)
	}
	x.until("#a merged", func() bool { return x.pull(a).Merged })
	if x.pull(b).Merged {
		t.Fatal("#b merged")
	}
}

// A held one whose check is run again by hand, and passes, is held no more.
func TestAHeldOneRunAgainIsReadAgain(t *testing.T) {
	x := newFx(t)
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	b := x.pr("b", map[string]string{"FAIL": "b\n"}, true)
	x.late = map[int64]bool{a: true}
	e := x.held(b, "its check failed")
	if err := x.as["bruce"].SetStatus(context.Background(), x.repo, e.Trial, forge.Status{Context: checkCtx, State: "success", Description: "run again"}); err != nil {
		t.Fatal(err)
	}
	x.until("#b passed", func() bool { e, ok := x.entry(b); return ok && e.Passed && e.Held == "" })
	x.late = nil
	x.until("both merged", func() bool { return x.pull(a).Merged && x.pull(b).Merged })
}

// One that conflicts with the one ahead is kept too until that one has its result: it fails, and
// the second, which merges onto main as it is, goes in.
func TestAConflictWithOneThatFailsIsNoFault(t *testing.T) {
	x := newFx(t)
	a := x.pr("a", map[string]string{"FAIL": "a\n", "same.txt": "a\n"}, true)
	b := x.pr("b", map[string]string{"same.txt": "b\n"}, true)
	x.late = map[int64]bool{a: true}
	x.held(b, "conflicts with main + #")
	x.late = nil
	x.until("#b merged", func() bool { return x.pull(b).Merged })
	if g, _ := x.gone(a); g.Result != "failed" || strings.Contains(x.comments(b), "Left the merge queue") {
		t.Fatalf("#a %+v; #b: %s", g, x.comments(b))
	}
}

func TestAConflictLeaves(t *testing.T) {
	x := newFx(t)
	g := x.pr("g", map[string]string{"same.txt": "g\n"}, true)
	h := x.pr("h", map[string]string{"same.txt": "h\n"}, true)
	x.until("h gone", func() bool { _, ok := x.gone(h); return ok })
	if gh, _ := x.gone(h); gh.Result != "conflict" {
		t.Fatalf("%+v", gh)
	}
	x.until("g merged", func() bool { return x.pull(g).Merged })
}

func TestACheckThatNeverReportsIsRunOnceMoreThenFails(t *testing.T) {
	x := newFx(t)
	x.q.C.Timeout = 4 * time.Second
	s := x.pr("s", map[string]string{"SILENT": "s\n"}, true)
	x.until("retried", func() bool { e, ok := x.entry(s); return ok && e.Retried })
	x.until("gone", func() bool { _, ok := x.gone(s); return ok })
	if g, _ := x.gone(s); g.Result != "failed" || !strings.Contains(g.Why, "no result") {
		t.Fatalf("%+v", g)
	}
}

// checked: the repository's own check has passed on n's trial.
func (x *fx) checked(n int64) bool {
	e, in := x.entry(n)
	if !in || e.Trial == "" {
		return false
	}
	st, err := x.as["bruce"].Statuses(context.Background(), x.repo, e.Trial)
	return err == nil && st[checkCtx].State == "success"
}

// One that changes what a further check is for waits for that one too, and merges once it passed.
// One behind it that doesn't, made on it, needs no such check of its own.
func TestACheckOfNamedPathsHoldsOnlyWhatChangesThem(t *testing.T) {
	x := newFx(t)
	v := x.pr("v", map[string]string{"vault/v.txt": "v\n"}, true)
	x.until("#v's own check passed", func() bool { return x.checked(v) })
	b := x.pr("b", map[string]string{"vault.txt": "b\n"}, true)
	x.until("#b passed behind it", func() bool { e, _ := x.entry(b); return e.Passed })
	if e, in := x.entry(v); !in || e.Passed || x.pull(v).Merged {
		t.Fatalf("let go without the check of vault/, which nobody has seen: %+v", e)
	}
	x.also = "success"
	x.until("both merged", func() bool { return x.pull(v).Merged && x.pull(b).Merged })
}

func TestAFailedCheckOfNamedPathsLeaves(t *testing.T) {
	x := newFx(t)
	x.also = "failure"
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	x.until("#a merged: it needn't pass there", func() bool { return x.pull(a).Merged })
	l := x.pr("l", map[string]string{"lock": "l\n"}, true)
	x.until("#l gone", func() bool { _, ok := x.gone(l); return ok })
	if g, _ := x.gone(l); g.Result != "failed" || x.pull(l).Merged || !strings.Contains(x.comments(l), vaultCtx) {
		t.Fatalf("%+v; comments: %s", g, x.comments(l))
	}
}

// A check of named paths that never reports fails it, like the repository's own, and is named.
func TestACheckOfNamedPathsThatNeverReportsFails(t *testing.T) {
	x := newFx(t)
	x.q.C.Timeout = 4 * time.Second
	v := x.pr("v", map[string]string{"vault/v.txt": "v\n"}, true)
	x.until("#v failed", func() bool { g, ok := x.gone(v); return ok && g.Result == "failed" })
	if x.pull(v).Merged || !strings.Contains(x.comments(v), vaultCtx+" (never seen) in 4s") {
		t.Fatalf("merged %v; comments: %s", x.pull(v).Merged, x.comments(v))
	}
}

// A check with a time limit of its own is waited for that long, past the others' limit.
func TestACheckWithALimitOfItsOwnIsWaitedFor(t *testing.T) {
	x := newFx(t)
	x.q.C.ChecksIf[0].Timeout = "1h"
	said := x.logged()
	v := x.pr("v", map[string]string{"vault/v.txt": "v\n"}, true)
	x.until("#v's own check passed", func() bool { return x.checked(v) })
	x.q.C.Timeout = time.Millisecond // long past
	for range 3 {
		if err := x.q.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if e, in := x.entry(v); !in || e.Retried || e.Passed {
		t.Fatalf("not waited for: %+v\n%s", e, said)
	}
	x.also = "success"
	x.until("#v merged", func() bool { return x.pull(v).Merged })
}

// Its trials lost with git's cache, the queue makes them again rather than guess what they change.
func TestALostCacheIsMadeAgainBeforeItsPathsAreRead(t *testing.T) {
	x := newFx(t)
	v := x.pr("v", map[string]string{"vault/v.txt": "v\n"}, true)
	x.until("#v's own check passed", func() bool { return x.checked(v) })
	was, _ := x.entry(v)
	x.q = x.queue(t.TempDir())
	x.until("#v's trial made again", func() bool { e, _ := x.entry(v); return e.Trial != "" && e.Trial != was.Trial })
	x.until("#v's own check passed again", func() bool { return x.checked(v) })
	if x.pull(v).Merged {
		t.Fatal("merged without the check of vault/")
	}
	x.also = "success"
	x.until("#v merged", func() bool { return x.pull(v).Merged })
}

// movesIn opens a pull request that moves README.md into kept/, and edits one that changes it where it was.
func (x *fx) movesIn() int64 {
	return x.changes("m", []map[string]any{{"operation": "update", "path": "kept/README.md", "from_path": "README.md", "sha": x.readme(), "content": x.text("")}})
}

func (x *fx) edits() int64 {
	return x.changes("e", []map[string]any{{"operation": "update", "path": "README.md", "sha": x.readme(), "content": x.text("a line more\n")}})
}

// text is README.md's with more after it, as the forge's API takes it.
func (x *fx) text(more string) string {
	x.t.Helper()
	var f struct {
		Content string `json:"content"`
	}
	x.raw("aae-dev", "GET", "/repos/aae-dev/"+x.name+"/contents/README.md", nil, &f)
	b, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil {
		x.t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString([]byte(string(b) + more))
}

func (x *fx) readme() string {
	x.t.Helper()
	var f struct {
		SHA string `json:"sha"`
	}
	x.raw("aae-dev", "GET", "/repos/aae-dev/"+x.name+"/contents/README.md", nil, &f)
	return f.SHA
}

// changes opens a pull request that does more to files than add them, as pr does.
func (x *fx) changes(branch string, files []map[string]any) int64 {
	x.t.Helper()
	x.raw("aae-dev", "POST", "/repos/aae-dev/"+x.name+"/contents", map[string]any{"branch": "main", "new_branch": branch, "message": branch, "files": files}, nil)
	var p struct {
		Number int64 `json:"number"`
	}
	x.raw("aae-dev", "POST", "/repos/"+x.repo+"/pulls", map[string]string{"head": "aae-dev:" + branch, "base": "main", "title": branch}, &p)
	x.approve(p.Number)
	return p.Number
}

// left is that one left the queue for want of ann's approval, and says of which path.
func (x *fx) left(n int64, path string) {
	x.t.Helper()
	x.until(fmt.Sprintf("#%d gone", n), func() bool { _, ok := x.gone(n); return ok })
	st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(n).Head)
	if g, _ := x.gone(n); err != nil || g.Result != "failed" || x.pull(n).Merged || st["merge-queue"].State != "failure" ||
		!strings.Contains(g.Why, "changes "+path+", and ann hasn't") || !strings.Contains(x.comments(n), "it changes "+path+". What changes that goes in only with ann's own approval") {
		x.t.Fatalf("%+v %+v %v; comments: %s", g, st, err, x.comments(n))
	}
}

// What only ann lets in goes in with her approval of that very commit, and with no other's.
func TestWhatOnlyOneLetsInWaitsForTheirApproval(t *testing.T) {
	x := newFx(t)
	g := x.pr("g", map[string]string{"kept/g.txt": "g\n"}, true)
	x.left(g, "kept")
	x.review("ann", g, "APPROVED", "", "yes")
	x.push(g, "g", "keys", "k\n") // which takes that approval back
	x.approve(g)
	x.again(g)
	x.until("#g gone again", func() bool { s, _ := x.q.Snapshot(); return len(s.Gone) == 2 })
	x.left(g, "keys, kept")
	x.review("ann", g, "APPROVED", "", "yes")
	x.again(g)
	x.until("#g merged", func() bool { return x.pull(g).Merged })
}

// Nor with hers of an older commit, where the branch's protection lets one stand through a push.
func TestHerApprovalOfAnOlderCommitDoesntDo(t *testing.T) {
	x := newFx(t)
	x.protect(map[string]any{"dismiss_stale_approvals": false})
	g := x.pr("g", map[string]string{"kept/g.txt": "g\n"}, false)
	x.review("ann", g, "APPROVED", "", "yes")
	x.push(g, "g", "kept/h.txt", "h\n")
	x.approve(g)
	x.schedule(g)
	x.left(g, "kept")
}

// Her yes to what is there holds for as long as that is as she approved it, whatever else moves in the pull request, and
// however often main is merged in or it is put on main anew.
func TestHerEarlierYesHoldsWhileThatIsAsSheApprovedIt(t *testing.T) {
	x := newFx(t)
	x.moveMain(map[string]string{"kept/old.txt": "1\n"})
	g := x.tree()
	g.git("checkout", "-qb", "g")
	g.write("kept/old.txt", "2\n")
	g.write("more.txt", "1\n")
	n := g.propose("g")
	x.review("ann", n, "APPROVED", "", "yes")
	x.mainGets("kept/new.txt", "of main's\n")
	g.git("pull", "-q", "--no-rebase", "--no-edit", "origin", "main")
	g.write("more.txt", "2\n")
	g.git("push", "-q", x.url+"/aae-dev/"+x.name+".git", "HEAD:refs/heads/g")
	x.pushed(n)

	// The commit that she saw is in no branch any more, and never came to the queue.
	h := x.tree()
	h.git("checkout", "-qb", "h")
	h.write("keys", "h\n")
	m := h.propose("h")
	x.review("ann", m, "APPROVED", "", "yes")
	h.git("commit", "-q", "--amend", "--date=2020-01-01T00:00:00Z", "-m", "h, said better")
	h.git("push", "-qf", x.url+"/aae-dev/"+x.name+".git", "HEAD:refs/heads/h")
	x.pushed(m)

	said := x.logged()
	for _, n := range []int64{n, m} {
		x.approve(n)
		x.schedule(n)
		x.until(fmt.Sprintf("#%d merged", n), func() bool { return x.pull(n).Merged })
		if !strings.Contains(said.String(), fmt.Sprintf("#%d: ann's earlier yes holds", n)) {
			t.Fatalf("#%d: %s", n, said)
		}
	}
}

// It doesn't where that is another now, or she isn't known to have seen it, or took it back.
func TestHerEarlierYesDoesntHold(t *testing.T) {
	type how = func(x *fx, g *tree, n int64)
	var ahead int64
	for name, c := range map[string]struct{ before, then, pushed how }{
		"another word in it": {then: func(x *fx, g *tree, n int64) { g.write("kept/old.txt", "3\n") }},
		"one of them by another name": {
			before: func(x *fx, g *tree, n int64) { g.write("kept/zz.conf", "1\n") },
			then: func(x *fx, g *tree, n int64) {
				g.git("mv", "kept/zz.conf", "kept/zz.conf ")
				g.git("commit", "-qm", "moved")
			}},
		"one more there": {then: func(x *fx, g *tree, n int64) { g.write("keys", "k\n") }},
		"a link, and what it leads to is another": {
			before: func(x *fx, g *tree, n int64) { g.link("kept/old.txt", "../more.txt") }},
		"it undoes main's newer one, which its diff didn't show then": {
			before: func(x *fx, g *tree, n int64) {
				o := x.tree()
				o.git("checkout", "-qb", "ahead")
				o.write("kept/old.txt", "newer\n")
				ahead = o.propose("ahead")
				g.git("fetch", "-q", "origin", fmt.Sprintf("refs/pull/%d/head", ahead))
				g.git("merge", "-q", "-s", "ours", "-m", "taken in", "FETCH_HEAD")
			},
			then: func(x *fx, g *tree, n int64) {
				x.past(ahead)
				g.git("fetch", "-q", "origin", "main")
				g.git("merge", "-q", "-s", "ours", "-m", "main", "origin/main")
			}},
		"main has another of it": {then: func(x *fx, g *tree, n int64) {
			x.mainGets("kept/old.txt", "main's\n")
			g.git("fetch", "-q", "origin", "main")
			g.git("merge", "-q", "-X", "ours", "-m", "main", "origin/main")
		}},
		"she took it back": {pushed: func(x *fx, g *tree, n int64) {
			x.raw("bruce", "PUT", "/repos/"+x.repo+"/collaborators/ann", map[string]string{"permission": "admin"}, nil)
			x.dismiss("ann", n)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			x := newFx(t)
			x.moveMain(map[string]string{"kept/old.txt": "1\n"})
			g := x.tree()
			g.git("checkout", "-qb", "g")
			g.write("kept/old.txt", "2\n")
			if c.before != nil {
				c.before(x, g, 0)
			}
			n := g.propose("g")
			x.review("ann", n, "APPROVED", "", "yes")
			if c.then != nil {
				c.then(x, g, n)
			}
			g.write("more.txt", "2\n")
			g.git("push", "-q", x.url+"/aae-dev/"+x.name+".git", "HEAD:refs/heads/g")
			x.pushed(n)
			x.approve(n)
			if c.pushed != nil {
				c.pushed(x, g, n)
			}
			x.schedule(n)
			x.until("#g gone", func() bool { _, ok := x.gone(n); return ok })
			if g, _ := x.gone(n); g.Result != "failed" || x.pull(n).Merged || !strings.Contains(g.Why, "ann hasn't approved it") {
				t.Fatalf("%+v; comments: %s", g, x.comments(n))
			}
		})
	}
}

// Let go on an earlier yes, it is stopped as she takes that back.
func TestHerEarlierYesTakenBackStopsOneLetGo(t *testing.T) {
	x := newFx(t)
	x.raw("bruce", "PUT", "/repos/"+x.repo+"/collaborators/ann", map[string]string{"permission": "admin"}, nil)
	x.protect(map[string]any{"status_check_contexts": []string{"merge-queue", "slow"}}) // so that the forge doesn't merge it at once
	g := x.pr("g", map[string]string{"kept/g.txt": "g\n"}, false)
	x.review("ann", g, "APPROVED", "", "yes")
	x.push(g, "g", "more.txt", "m\n")
	x.approve(g)
	x.schedule(g)
	x.until("#g let go", func() bool { e, _ := x.entry(g); return !e.Released.IsZero() })
	x.q.Tick(context.Background())
	if _, in := x.entry(g); !in {
		t.Fatalf("stopped, and her yes holds: %s", x.comments(g))
	}
	x.dismiss("ann", g)
	x.until("#g stopped", func() bool { _, in := x.entry(g); return !in })
	if left, _ := x.gone(g); !strings.Contains(left.Why, "only ann lets in") || x.pull(g).Merged {
		t.Fatalf("%+v", left)
	}
}

// mainGets: another change of a file goes in, past the queue.
func (x *fx) mainGets(name, content string) {
	x.t.Helper()
	g := x.tree()
	g.git("checkout", "-qb", "of-main")
	g.write(name, content)
	x.past(g.propose("of-main"))
}

// dismiss: who dismisses their own approvals.
func (x *fx) dismiss(who string, n int64) {
	x.t.Helper()
	rs, err := x.as["bruce"].Reviews(context.Background(), x.repo, n)
	if err != nil {
		x.t.Fatal(err)
	}
	for _, r := range rs {
		if r.User == who {
			x.raw(who, "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/dismissals", x.repo, n, r.ID), map[string]string{"message": "not after all"}, nil)
		}
	}
}

// Taken back once it was let go, it stops it: the forge, which knows nothing of whose approval it needs, would merge it.
func TestHerApprovalTakenBackStopsOneLetGo(t *testing.T) {
	x := newFx(t)
	x.protect(map[string]any{"status_check_contexts": []string{"merge-queue", "slow"}}) // so that the forge doesn't merge it at once
	g := x.pr("g", map[string]string{"kept/g.txt": "g\n"}, false)
	x.review("ann", g, "APPROVED", "", "yes")
	x.schedule(g)
	x.until("#g let go", func() bool { e, _ := x.entry(g); return !e.Released.IsZero() })
	x.q.Tick(context.Background())
	if _, in := x.entry(g); !in {
		t.Fatalf("stopped, and her approval stands: %s", x.comments(g))
	}
	rs, err := x.as["bruce"].Reviews(context.Background(), x.repo, g)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.User == "ann" {
			x.raw("bruce", "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/dismissals", x.repo, g, r.ID), map[string]string{"message": "not after all"}, nil)
		}
	}
	x.until("#g stopped", func() bool { _, in := x.entry(g); return !in })
	x.raw("bruce", "POST", "/repos/"+x.repo+"/statuses/"+x.pull(g).Head, map[string]string{"context": "slow", "state": "success"}, nil)
	st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(g).Head)
	if s := st["merge-queue"]; err != nil || s.State != "failure" || !strings.Contains(s.Description, "only ann lets in") || x.pull(g).Merged {
		t.Fatalf("%+v %v, merged %v", s, err, x.pull(g).Merged)
	}
}

// Her own she can't approve, says the forge: it is told what does work.
func TestHerOwnIsToldWhatWorks(t *testing.T) {
	x := newFx(t)
	x.raw("ann", "POST", "/repos/"+x.repo+"/contents/keys", map[string]string{"branch": "main", "new_branch": "hers", "message": "keys", "content": base64.StdEncoding.EncodeToString([]byte("k\n"))}, nil)
	var p struct {
		Number int64 `json:"number"`
	}
	x.raw("ann", "POST", "/repos/"+x.repo+"/pulls", map[string]string{"head": "hers", "base": "main", "title": "hers"}, &p)
	x.approve(p.Number)
	x.schedule(p.Number)
	x.left(p.Number, "keys")
	if c := x.comments(p.Number); !strings.Contains(c, "close this one, then have another account open one with the same commits, for ann to approve") {
		t.Fatal(c)
	}
}

// One that leaves them alone needs none, though the branch has newer ones than it was made on.
func TestOneThatLeavesThemAloneGoesIn(t *testing.T) {
	x := newFx(t)
	x.moveMain(map[string]string{"kept/new.txt": "new\n", "keys": "k\n"})
	b := x.pr("b", map[string]string{"kept.txt": "b\n"}, true)
	x.until("#b merged", func() bool { return x.pull(b).Merged })
}

// One ahead, which ann approved, moves a file into the folder; one behind it, looked at before that, changes the file
// where it was. git puts that into the moved one, so it is ann's too: said once it is made on the other, not before.
func TestAFileMovedInAheadOfItsChange(t *testing.T) {
	x := newFx(t)
	m, e := x.movesIn(), x.edits()
	x.review("ann", m, "APPROVED", "", "yes")
	x.schedule(m)
	x.schedule(e)
	x.until("#m merged", func() bool { return x.pull(m).Merged })
	x.left(e, "kept")
}

// Its trial lost with git's cache once it had passed, it is made again rather than let go unread.
func TestALostTrialIsntLetGoUnread(t *testing.T) {
	x := newFx(t)
	x.q.C.ChecksIf = nil
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	x.late = map[int64]bool{a: true}
	b := x.pr("b", map[string]string{"kept/b.txt": "b\n"}, true)
	x.until("#b passed behind #a", func() bool { e, _ := x.entry(b); return e.Passed })
	x.q = x.queue(t.TempDir())
	x.q.C.ChecksIf = nil
	said := x.logged()
	x.late = nil
	x.left(b, "kept")
	if !x.pull(a).Merged || strings.Contains(said.String(), "can't be told") {
		t.Fatalf("#a merged %v; %s", x.pull(a).Merged, said)
	}
}

// tree is a clone to make by git what no call of the forge's makes, as aae-dev, dated at.
type tree struct {
	x   *fx
	dir string
	at  time.Time
}

func (x *fx) tree() *tree {
	g := &tree{x: x, dir: x.t.TempDir()}
	g.git("clone", "-q", x.url+"/"+x.repo+".git", ".")
	return g
}

func (g *tree) git(args ...string) string { g.x.t.Helper(); return g.gitAs("aae-dev", args...) }

func (g *tree) gitAs(who string, args ...string) string {
	g.x.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "http.extraHeader=Authorization: token " + g.x.tok[who]}, args...)...)
	cmd.Dir = g.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if !g.at.IsZero() {
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE="+g.at.Format(time.RFC3339), "GIT_COMMITTER_DATE="+g.at.Format(time.RFC3339))
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.x.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// write commits a file on the branch that is checked out.
func (g *tree) write(name, content string) {
	g.x.t.Helper()
	if err := os.WriteFile(g.dir+"/"+name, []byte(content), 0o600); err != nil {
		g.x.t.Fatal(err)
	}
	g.git("add", name)
	g.git("commit", "-qm", name)
}

// link commits a link in a file's place.
func (g *tree) link(name, to string) {
	g.x.t.Helper()
	os.Remove(g.dir + "/" + name)
	if err := os.Symlink(to, g.dir+"/"+name); err != nil {
		g.x.t.Fatal(err)
	}
	g.git("add", name)
	g.git("commit", "-qm", name)
}

// propose pushes the branch that is checked out to aae-dev's fork, and opens its pull request, approved.
func (g *tree) propose(branch string) int64 {
	x := g.x
	x.t.Helper()
	g.git("push", "-q", x.url+"/aae-dev/"+x.name+".git", "HEAD:refs/heads/"+branch)
	var p struct {
		Number int64 `json:"number"`
	}
	x.raw("aae-dev", "POST", "/repos/"+x.repo+"/pulls", map[string]string{"head": "aae-dev:" + branch, "base": "main", "title": branch}, &p)
	x.pushed(p.Number)
	x.approve(p.Number)
	return p.Number
}

// shows are the files in a pull request's diff.
func (x *fx) shows(n int64) (names []string) {
	x.t.Helper()
	var fs []struct {
		Name string `json:"filename"`
	}
	x.raw("aae-review", "GET", fmt.Sprintf("/repos/%s/pulls/%d/files", x.repo, n), nil, &fs)
	for _, f := range fs {
		names = append(names, f.Name)
	}
	return names
}

// key is what main has in the file that the change ahead sets.
func (x *fx) key() string {
	x.t.Helper()
	var f struct {
		Content string `json:"content"`
	}
	x.raw("bruce", "GET", "/repos/"+x.repo+"/contents/README.md?ref=main", nil, &f)
	b, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil {
		x.t.Fatal(err)
	}
	return string(b)
}

// sentBack: it left, and main has kept the newer key.
func (x *fx) sentBack(n int64) {
	x.t.Helper()
	x.sent(n)
	if x.key() != "NEW\n" {
		x.t.Fatalf("main has %q", x.key())
	}
}

// sent: it left, as its merge may not be what was shown, and is told what to do.
func (x *fx) sent(n int64) {
	x.t.Helper()
	x.until(fmt.Sprintf("#%d gone", n), func() bool { _, ok := x.gone(n); return ok })
	if g, _ := x.gone(n); g.Result != "failed" || !strings.Contains(g.Why, "may not be what was shown") || x.pull(n).Merged || x.queueStatus(n) != "failure" ||
		!strings.Contains(x.comments(n), "erge main into the branch") || !strings.Contains(x.comments(n), "see in the diff against main") {
		x.t.Fatalf("%+v; comments: %s", g, x.comments(n))
	}
}

// One took in the change ahead of it and kept nothing of that, which its diff can't show while that change isn't in the
// branch. Git would merge it from that change, and so undo it. An honest one beside it goes in, and so does this one
// once it has taken the branch in, and its diff says what it does (design.md D13).
func TestWhatUndoesTheOneAheadUnseenIsSentBack(t *testing.T) {
	x := newFx(t)
	g := x.tree()
	g.git("checkout", "-qb", "ahead")
	g.write("README.md", "NEW\n")
	ahead := g.propose("ahead")
	g.git("checkout", "-qb", "undoes", "origin/main")
	g.write("mine", "m\n")
	g.git("merge", "-q", "-s", "ours", "-m", "nothing of it is kept", "ahead")
	undoes := g.propose("undoes")
	g.git("checkout", "-qb", "honest", "origin/main")
	g.write("other", "o\n")
	honest := g.propose("honest")
	if s := x.shows(undoes); !slices.Equal(s, []string{"mine"}) {
		t.Fatalf("its diff shows %v, or this shows nothing", s)
	}
	for _, n := range []int64{ahead, undoes, honest} {
		x.schedule(n)
	}
	x.sentBack(undoes)
	x.until("#honest merged", func() bool { return x.pull(honest).Merged })
	if !x.pull(ahead).Merged || x.key() != "NEW\n" {
		t.Fatalf("ahead merged %v, main has %q", x.pull(ahead).Merged, x.key())
	}

	g.git("fetch", "-q", "origin")
	g.git("checkout", "-q", "undoes")
	g.git("merge", "-q", "-m", "main", "origin/main")
	g.git("checkout", "origin/main", "--", "README.md") // git, too, takes the old one
	g.git("commit", "-q", "--amend", "--no-edit")
	g.git("push", "-q", x.url+"/aae-dev/"+x.name+".git", "undoes")
	x.pushed(undoes)
	x.approve(undoes)
	x.again(undoes)
	x.until("#undoes merged", func() bool { return x.pull(undoes).Merged })
	if x.key() != "NEW\n" {
		t.Fatalf("main has %q", x.key())
	}
}

// Nor does it help to have the very merge that the branch then gets, made before the branch had it: it carries its time.
func TestTheBranchesNextMergeMadeBeforehandIsSentBack(t *testing.T) {
	x := newFx(t)
	g := x.tree()
	g.git("checkout", "-qb", "ahead")
	g.write("README.md", "NEW\n")
	g.git("checkout", "-q", "main")
	g.at = time.Now().Add(time.Hour)
	g.git("merge", "-q", "--no-ff", "-m", "as the forge will make it", "ahead")
	g.at = time.Time{}
	g.git("checkout", "-qb", "undoes", "origin/main")
	g.write("mine", "m\n")
	g.git("merge", "-q", "-s", "ours", "-m", "nothing of it is kept", "main")
	undoes := g.propose("undoes")
	if s := x.shows(undoes); !slices.Equal(s, []string{"mine"}) {
		t.Fatalf("its diff shows %v, or this shows nothing", s)
	}
	x.protect(map[string]any{"enable_push": true})
	g.gitAs("bruce", "push", "-q", "origin", "main")
	x.schedule(undoes)
	x.sentBack(undoes)
}

// One was approved while it pointed at another branch, an older main: its diff there said nothing of the older key that it
// holds. Pointed at main, its approvals stand on the forge, and it is sent back.
func TestOneApprovedAgainstAnotherBranchIsSentBack(t *testing.T) {
	x := newFx(t)
	x.raw("bruce", "POST", "/repos/"+x.repo+"/branches", map[string]string{"new_branch_name": "older", "old_ref_name": "main"}, nil)
	x.raw("bruce", "POST", "/repos/"+x.repo+"/branch_protections", map[string]any{"rule_name": "older", "enable_approvals_whitelist": true, "approvals_whitelist_username": []string{"aae-review"}}, nil) // so that the forge counts it
	g := x.tree()
	old, err := os.ReadFile(g.dir + "/README.md")
	if err != nil {
		t.Fatal(err)
	}
	x.changes("newer", []map[string]any{{"operation": "update", "path": "README.md", "sha": x.readme(), "content": base64.StdEncoding.EncodeToString([]byte("NEW\n"))}})
	x.past(1)
	g.git("fetch", "-q", "origin")
	g.git("checkout", "-qb", "undoes", "origin/main")
	g.write("README.md", string(old))
	g.write("mine", "m\n")
	g.git("push", "-q", x.url+"/aae-dev/"+x.name+".git", "HEAD:refs/heads/undoes")
	var p struct {
		Number int64 `json:"number"`
	}
	x.raw("aae-dev", "POST", "/repos/"+x.repo+"/pulls", map[string]string{"head": "aae-dev:undoes", "base": "older", "title": "undoes"}, &p)
	x.pushed(p.Number)
	if s := x.shows(p.Number); !slices.Equal(s, []string{"mine"}) {
		t.Fatalf("its diff shows %v, or this shows nothing", s)
	}
	x.approve(p.Number)
	x.raw("aae-dev", "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", x.repo, p.Number), map[string]string{"base": "main"}, nil)
	x.pushed(p.Number)
	x.schedule(p.Number)
	x.sentBack(p.Number)
	if c := x.comments(p.Number); !strings.Contains(c, "open another pull request from it") {
		t.Fatal(c)
	}
}

// One was approved when its newest commit had come while it was closed, while the forge may still show the diff of the one before.
// The commit is then brought to the forge's own copy, its approvals standing: replaced and brought back, which the forge notes; so
// also one that was noted before, replaced by an honest one and brought back while it was closed; or, of that one, with nothing noted,
// by a branch deleted and made again. Or whoever was shown it takes their time, and sends the approval when it has been noted.
func TestOneApprovedOnAnotherCommitsDiffIsSentBack(t *testing.T) {
	for _, how := range []string{"new", "brought back", "made again", "sent later"} {
		t.Run(how, func(t *testing.T) { approvedOnAnother(t, how) })
	}
}

func approvedOnAnother(t *testing.T, how string) {
	x := newFx(t)
	g := x.tree()
	old, err := os.ReadFile(g.dir + "/README.md")
	if err != nil {
		t.Fatal(err)
	}
	x.changes("newer", []map[string]any{{"operation": "update", "path": "README.md", "sha": x.readme(), "content": base64.StdEncoding.EncodeToString([]byte("NEW\n"))}})
	x.past(1)
	g.git("fetch", "-q", "origin")
	g.git("checkout", "-qb", "undoes", "origin/main")
	g.write("mine", "m\n")
	honest := g.git("rev-parse", "HEAD")
	n := g.propose("undoes")
	push := func(at string) {
		t.Helper()
		g.git("push", "-qf", x.url+"/aae-dev/"+x.name+".git", at+":refs/heads/undoes")
	}
	noted := func(commit string, times int) {
		t.Helper()
		x.until(fmt.Sprintf("%d pushes of it are noted", times), func() bool {
			var evs []struct {
				Type string `json:"type"`
				Body string `json:"body"`
			}
			x.raw("bruce", "GET", fmt.Sprintf("/repos/%s/issues/%d/timeline", x.repo, n), nil, &evs)
			named := 0
			for _, e := range evs {
				if e.Type == "pull_push" && strings.Contains(e.Body, commit) {
					named++
				}
			}
			return named == times
		})
		x.pushed(n)
	}
	g.write("README.md", string(old))
	hidden, already := g.git("rev-parse", "HEAD"), 0
	if how == "brought back" || how == "made again" {
		push(hidden)
		noted(hidden, 1)
		push(honest)
		noted(hidden, 2)
		already = 2
	}
	x.state(n, "closed")
	push(hidden)
	g.git("push", "-q", x.url+"/aae-dev/"+x.name+".git", "HEAD:refs/heads/carrier") // brings the commit into the repository
	var c struct {
		Number int64 `json:"number"`
	}
	x.raw("aae-dev", "POST", "/repos/"+x.repo+"/pulls", map[string]string{"head": "aae-dev:carrier", "base": "main", "title": "carrier"}, &c)
	x.pushed(c.Number)          // the forge has worked through what was pushed: opened again before, it would note the commit at once,
	time.Sleep(2 * time.Second) // and show its diff, as it should
	x.state(n, "open")
	x.until("the commit is its head", func() bool { return x.pull(n).Head == hidden })
	if s := x.shows(n); !slices.Equal(s, []string{"mine"}) {
		t.Fatalf("its diff shows %v, or this shows nothing", s)
	}
	if how != "sent later" {
		x.review("aae-review", n, "APPROVED", hidden, "ok")
	}
	time.Sleep(1100 * time.Millisecond) // the timeline's order is by the second
	if how == "made again" {
		push("")
		x.until("closed with its branch", func() bool { return x.pull(n).State == "closed" })
		push(hidden)
		x.state(n, "open")
		x.until("the forge has it in its own copy", func() bool { return len(x.shows(n)) == 2 })
		noted(hidden, already)
	} else {
		g.git("commit", "-q", "--amend", "-m", "its twin")
		push("HEAD")
		noted(hidden, already+1)
		push(hidden)
		noted(hidden, already+2)
	}
	x.until("it is its head again", func() bool { return x.pull(n).Head == hidden })
	if how == "sent later" {
		x.review("aae-review", n, "APPROVED", hidden, "ok")
	}
	rs, err := x.as["bruce"].Reviews(context.Background(), x.repo, n)
	if ok, _ := x.q.C.weigh(rs, hidden); err != nil || !ok {
		t.Fatalf("its approval doesn't stand, so this shows nothing: %+v %v", rs, err)
	}
	x.schedule(n)
	x.sentBack(n)
	if c := x.comments(n); !strings.Contains(c, "It was closed for a time") || !strings.Contains(c, "open another pull request from it") {
		t.Fatal(c)
	}
}

// onDisk is git update-ref in the forge's own repository: for what the forge does only when something fails there.
func (x *fx) onDisk(args ...string) {
	x.t.Helper()
	dir := filepath.Join(filepath.Dir(os.Getenv("MQ_FORGE_JSON")), "repos", x.repo+".git")
	if out, err := exec.Command("git", append([]string{"-C", dir, "update-ref"}, args...)...).CombinedOutput(); err != nil {
		x.t.Fatalf("%v: %s", err, out)
	}
}

// One is pushed to while it is closed, and opened again: the forge names the new commit as its head, and keeps its own copy
// (refs/pull/N/head), which the trials are made from, at the one before, for good. Or it failed as it took a push in, or has lost
// the copy (both done here on its disk). Each leaves, told what works, and the one behind them goes in. What they are told does work.
func TestOneWhoseCommitTheForgeHasntTakenInDoesntHoldTheOthers(t *testing.T) {
	x := newFx(t)
	began := time.Now()
	x.q.Now = func() time.Time { return began.Add(20 * time.Since(began)) } // its minute is three seconds
	g := x.tree()
	copyOf := func(n int64) string {
		at, _, _ := strings.Cut(g.git("ls-remote", "origin", fmt.Sprintf("refs/pull/%d/head", n)), "\t")
		return at
	}
	push := func(branch string) {
		t.Helper()
		g.git("push", "-q", x.url+"/aae-dev/"+x.name+".git", "HEAD:refs/heads/"+branch)
	}
	// another commits what leaves the diff as it was: with another diff the forge has the approval stale at once, and it stays out.
	another := func() string {
		g.git("commit", "-q", "--allow-empty", "-m", "nothing more")
		return g.git("rev-parse", "HEAD")
	}

	g.git("checkout", "-qb", "closed", "origin/main")
	g.write("c", "c\n")
	closed, had := g.propose("closed"), g.git("rev-parse", "HEAD")
	x.state(closed, "closed")
	head := another()
	push("closed")
	push("carrier") // brings the commit into the repository, without which nobody can approve it
	var c struct {
		Number int64 `json:"number"`
	}
	x.raw("aae-dev", "POST", "/repos/"+x.repo+"/pulls", map[string]string{"head": "aae-dev:carrier", "base": "main", "title": "carrier"}, &c)
	x.pushed(c.Number)
	time.Sleep(2 * time.Second) // opened again before the forge has worked through the push, it would take the commit up
	x.state(closed, "open")
	x.review("aae-review", closed, "APPROVED", head, "ok")
	x.schedule(closed)

	g.git("checkout", "-qb", "failed", "origin/main")
	g.write("f", "f\n")
	failed, before := g.propose("failed"), g.git("rev-parse", "HEAD")
	another()
	push("failed")
	x.pushed(failed)
	x.approve(failed)
	x.schedule(failed)
	x.onDisk(fmt.Sprintf("refs/pull/%d/head", failed), before)

	lost := x.pr("lost", map[string]string{"l": "l\n"}, true)
	x.onDisk("-d", fmt.Sprintf("refs/pull/%d/head", lost))
	honest := x.pr("honest", map[string]string{"h": "h\n"}, true)

	x.q.Tick(context.Background())
	for _, n := range []int64{closed, failed, lost, honest} {
		if _, in := x.entry(n); !in {
			t.Fatalf("#%d isn't in the queue: this shows nothing", n)
		}
	}
	x.until("#honest merged", func() bool { return x.pull(honest).Merged })
	if copyOf(closed) != had || copyOf(failed) != before || copyOf(lost) != "" {
		t.Fatalf("the forge's own copies are at %q, %q and %q: this shows nothing", copyOf(closed), copyOf(failed), copyOf(lost))
	}
	for n, says := range map[int64][]string{
		closed: {"is still at " + short(had), "No push mends that here", "open another pull request from it"},
		failed: {"is still at " + short(before), "make an empty commit", "and push"},
		lost:   {"isn't there", "make an empty commit", "and push"},
	} {
		x.until(fmt.Sprintf("#%d is told", n), func() bool { return x.queueStatus(n) == "failure" })
		gone, _ := x.gone(n)
		for _, w := range append(says, "**Left the merge queue: the forge hasn't taken in its newest commit.**", "Its newest commit is "+short(x.pull(n).Head)) {
			if c := x.comments(n); gone.Result != "failed" || x.pull(n).Merged || strings.Count(c, w) != 1 {
				t.Fatalf("#%d: %+v; not once %q: %s", n, gone, w, c)
			}
		}
	}

	g.git("checkout", "-q", "failed")
	another()
	push("failed")
	x.pushed(failed)
	x.approve(failed)
	x.again(failed)
	x.push(lost, "lost", "more", "m\n")
	x.approve(lost)
	x.again(lost)
	g.git("checkout", "-q", "closed")
	x.state(closed, "closed")
	x.state(c.Number, "closed")
	other := g.propose("closed")
	x.schedule(other)
	x.until("what they were told works", func() bool { return x.pull(failed).Merged && x.pull(lost).Merged && x.pull(other).Merged })
}

// One that the forge takes in a little later keeps its place, and goes in.
func TestOneWhoseCommitTheForgeTakesInLateGoesIn(t *testing.T) {
	x := newFx(t)
	n := x.pr("late", map[string]string{"l": "l\n"}, true)
	ref, head := fmt.Sprintf("refs/pull/%d/head", n), x.pull(n).Head
	x.onDisk("-d", ref)
	x.q.Tick(context.Background())
	if e, _ := x.entry(n); e.Untaken.IsZero() || e.Trial != "" {
		t.Fatalf("it wasn't waited for: this shows nothing: %+v", e)
	}
	x.onDisk(ref, head)
	x.q.Tick(context.Background())
	if e, _ := x.entry(n); !e.Untaken.IsZero() || e.Trial == "" {
		t.Fatalf("taken in, it has no trial: %+v", e)
	}
	x.until("#late merged", func() bool { return x.pull(n).Merged })
}

// One whose newest commit came sooner after the commit it starts from than can be told apart is sent back too.
func TestOneTooCloseToWhereItPartsIsSentBack(t *testing.T) {
	x := newFx(t)
	x.q.C.Margin = time.Hour
	n := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	x.until("#a gone", func() bool { _, ok := x.gone(n); return ok })
	if c := x.comments(n); x.pull(n).Merged || !strings.Contains(c, "or within 1h0m0s") {
		t.Fatal(c)
	}
}

// stopping ends the look it is in as the forge is asked who joins: a deploy's SIGTERM, or a look out of time.
type stopping struct {
	Forge
	at   int64 // one that isn't in the queue: those in it are read earlier in a look
	stop func()
}

func (f stopping) Scheduled(ctx context.Context, repo string, n int64) (bool, string, time.Time, error) {
	if n == f.at {
		f.stop()
	}
	return f.Forge.Scheduled(ctx, repo, n)
}

// Stopped in the middle of a look, the queue keeps the trials whose checks run: that git was
// stopped before it could say whether it has one doesn't make it lost.
func TestALookCutShortKeepsTheRunningTrials(t *testing.T) {
	x := newFx(t)
	v := x.pr("v", map[string]string{"vault/v.txt": "v\n"}, true)
	x.until("#v's own check passed", func() bool { return x.checked(v) })
	was, _ := x.entry(v)
	w := x.pr("w", map[string]string{"w.txt": "w\n"}, false) // not asked for: its schedule is looked at
	ctx, stop := context.WithCancel(context.Background())
	stopped := false
	x.q.F = stopping{x.as[account], w, func() { stopped = true; stop() }}
	x.q.Tick(ctx)
	if !stopped {
		t.Fatal("nobody's schedule was read: this shows nothing")
	}
	x.q = x.queue(t.TempDir())
	if e, in := x.entry(v); !in || was.Trial == "" || e.Trial != was.Trial {
		t.Fatalf("its trial was %s, and is %s after the stop", was.Trial, e.Trial)
	}
}

func TestARestartGoesOnWhereItWas(t *testing.T) {
	x := newFx(t)
	r1 := x.pr("r1", map[string]string{"r1.txt": "1\n"}, true)
	r2 := x.pr("r2", map[string]string{"r2.txt": "2\n"}, true)
	x.until("checking", func() bool { e, ok := x.entry(r2); return ok && e.Trial != "" })
	before, _ := x.q.Snapshot()
	x.q = x.queue(x.t.TempDir()) // a new process, its git cache gone too
	after, _ := x.q.Snapshot()
	if len(after.Entries) != len(before.Entries) || after.Entries[0].Number != before.Entries[0].Number {
		t.Fatalf("lost: %+v vs %+v", after.Entries, before.Entries)
	}
	x.until("both merged", func() bool { return x.pull(r1).Merged && x.pull(r2).Merged })
}

func TestAMergePastTheQueueIsSaidAndTheChecksStartAgain(t *testing.T) {
	x := newFx(t)
	k := x.pr("k", map[string]string{"k.txt": "k\n"}, true)
	o := x.pr("o", map[string]string{"o.txt": "o\n"}, false)
	x.until("k checking", func() bool { e, ok := x.entry(k); return ok && e.Trial != "" })
	// bruce, an administrator of the forge, merges o past the rule (force_merge).
	x.past(o)
	x.until("k merged, on the new main", func() bool { return x.pull(k).Merged })
	if !x.has(x.pull(k).MergeCommit, "o.txt") {
		t.Fatal("k merged on the old main")
	}
	var is []struct {
		Title string `json:"title"`
	}
	x.raw("bruce", "GET", "/repos/"+x.repo+"/issues?state=open&type=issues", nil, &is)
	if len(is) == 0 || !strings.Contains(is[0].Title, "moved outside the queue") {
		t.Fatalf("nobody told: %+v", is)
	}
}

// lostReply is a forge that opens the check's pull request, once, and loses the reply.
type lostReply struct {
	*forge.Forgejo
	lost bool
}

func (l *lostReply) OpenPull(ctx context.Context, repo, head, base, title, body string) (int64, error) {
	n, err := l.Forgejo.OpenPull(ctx, repo, head, base, title, body)
	if err == nil && !l.lost {
		l.lost = true
		return 0, fmt.Errorf("the reply was lost (it opened #%d)", n)
	}
	return n, err
}

// The forge opened a check's pull request and the reply was lost: the next look takes that one
// (409, already open) and goes on, and the pull request merges.
func TestALostReplyToOpeningTheCheckIsTakenUp(t *testing.T) {
	x := newFx(t)
	lr := &lostReply{Forgejo: x.as[trials]}
	x.q.T = lr
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	x.until("#a merged", func() bool { return x.pull(a).Merged })
	if !lr.lost {
		t.Fatal("no reply was lost")
	}
}

// refusing is a forge that takes no comment (code comment) or failure status (code status), where one is set.
type refusing struct {
	Forge
	comment, status int
	tried           int // how many comments were asked for
}

func (f *refusing) Comment(ctx context.Context, repo string, n int64, text string) error {
	f.tried++
	if f.comment != 0 {
		return &forge.Error{Method: "POST", Path: "comments", Code: f.comment}
	}
	return f.Forge.Comment(ctx, repo, n, text)
}

func (f *refusing) SetStatus(ctx context.Context, repo, sha string, s forge.Status) error {
	if f.status != 0 && s.State == "failure" {
		return &forge.Error{Method: "POST", Path: "statuses", Code: f.status}
	}
	return f.Forge.SetStatus(ctx, repo, sha, s)
}

func (x *fx) queueStatus(n int64) string {
	x.t.Helper()
	st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(n).Head)
	if err != nil {
		x.t.Fatal(err)
	}
	return st["merge-queue"].State
}

// Why one left is said on it once the forge takes it, after a restart too, and once: the comment, and
// only then the status, by which others are told to read it.
func TestWhyOneLeftIsSaidOnceTheForgeTakesIt(t *testing.T) {
	x := newFx(t)
	ctx := context.Background()
	f := &refusing{Forge: x.as[account], comment: http.StatusBadGateway}
	x.q.F = f
	n := x.pr("f", map[string]string{"FAIL": "x\n"}, true)
	x.until("#f gone", func() bool { _, ok := x.gone(n); return ok })
	if _, shown := x.q.Snapshot(); !strings.Contains(shown, "can't tell yet") {
		t.Fatalf("the page doesn't say it: %q", shown)
	}
	if st := x.queueStatus(n); st != "pending" {
		t.Fatalf("status %q before the comment that says why", st)
	}
	x.q = x.queue(t.TempDir()) // a new process
	f.comment, f.status = 0, http.StatusBadGateway
	x.q.F = f
	for range 2 {
		if err := x.q.Tick(ctx); err == nil {
			t.Fatal("it isn't said that the status wasn't taken")
		}
	}
	f.status = 0
	for range 2 {
		if err := x.q.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if c := x.comments(n); strings.Count(c, "Left the merge queue: its check failed") != 1 || !strings.Contains(c, "What the log says") && !strings.Contains(c, "log couldn't be read") {
		t.Fatalf("comments: %s", c)
	}
	if st := x.queueStatus(n); st != "failure" {
		t.Fatalf("status %q", st)
	}
}

// One that is in the queue again, at the same commit, before its status was taken keeps the status of its place.
func TestALateFailureDoesntTouchOneThatJoinedAgain(t *testing.T) {
	x := newFx(t)
	f := &refusing{Forge: x.as[account], status: http.StatusBadGateway}
	x.q.F = f
	n := x.pr("f", map[string]string{"FAIL": "x\n"}, true)
	x.until("#f gone", func() bool { _, ok := x.gone(n); return ok })
	f.status = 0
	x.again(n)
	if err := x.q.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, in := x.entry(n); !in || x.queueStatus(n) != "pending" {
		t.Fatalf("in the queue: %v, status %q", in, x.queueStatus(n))
	}
	if s, _ := x.q.Snapshot(); len(s.Untold) != 0 {
		t.Fatalf("still kept: %+v", s.Untold)
	}
}

// Two pull requests can have one commit, and a status is the commit's: that one of them left doesn't
// take away the pass of the other.
func TestOneThatLeavesDoesntTakeThePassOfItsCommit(t *testing.T) {
	x := newFx(t)
	f := x.pr("f", map[string]string{"f.txt": "f\n"}, true)
	x.raw("aae-dev", "POST", "/repos/aae-dev/"+x.name+"/branches", map[string]string{"new_branch_name": "g", "old_ref_name": "f"}, nil)
	var p struct {
		Number int64 `json:"number"`
	}
	x.raw("aae-dev", "POST", "/repos/"+x.repo+"/pulls", map[string]string{"head": "aae-dev:g", "base": "main", "title": "g"}, &p)
	g := p.Number
	x.approve(g)
	x.schedule(g)
	if x.pull(f).Head != x.pull(g).Head {
		t.Fatal("they don't share the commit: this would show nothing")
	}
	x.late = map[int64]bool{f: true, g: true}
	x.until("both are checked", func() bool {
		a, _ := x.entry(f)
		b, _ := x.entry(g)
		return a.Trial != "" && b.Trial != ""
	})
	x.late = nil
	x.until("#f's check has passed at the forge", func() bool {
		e, _ := x.entry(f)
		x.ci()
		st, err := x.as["bruce"].Statuses(context.Background(), x.repo, e.Trial)
		return err == nil && st[checkCtx].State == "success"
	})
	x.state(g, "closed")
	x.until("#g gone", func() bool { _, ok := x.gone(g); return ok })
	x.until("#f merged", func() bool { return x.pull(f).Merged })
}

// What was to be said on a pull request that is gone isn't tried for ever.
func TestNothingIsKeptForOneThatIsGone(t *testing.T) {
	x := newFx(t)
	f := &refusing{Forge: x.as[account], comment: http.StatusNotFound}
	x.q.F = f
	n := x.pr("f", map[string]string{"FAIL": "x\n"}, true)
	x.until("#f gone", func() bool { _, ok := x.gone(n); return ok })
	for range 2 {
		if err := x.q.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if s, _ := x.q.Snapshot(); f.tried != 1 || len(s.Untold) != 0 {
		t.Fatalf("tried %d times, kept %+v", f.tried, s.Untold)
	}
}

// issues are those open, oldest first, each its title and its text.
func (x *fx) issues() []string {
	x.t.Helper()
	var is []struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	x.raw("bruce", "GET", "/repos/"+x.repo+"/issues?state=open&type=issues&limit=50", nil, &is)
	var out []string
	for _, i := range is {
		out = append(out, i.Title+": "+i.Body)
	}
	slices.Reverse(out)
	return out
}

// Each change of the branch's protection is said to Bruce, by an issue, also one back to a rule he
// was told of before; the first look at a rule as it should be says nothing, nor one with no change.
func TestAChangeOfTheProtectionIsSaidEachTime(t *testing.T) {
	x := newFx(t)
	look := func(what string, want int) {
		t.Helper()
		for range 2 {
			if err := x.q.Tick(context.Background()); err != nil {
				t.Fatal(err)
			}
			if is := x.issues(); len(is) != want {
				t.Fatalf("%s: %d issues, not %d: %v", what, len(is), want, is)
			}
		}
	}
	off := map[string]any{"enable_status_check": false, "status_check_contexts": []string{}}
	on := map[string]any{"enable_status_check": true, "status_check_contexts": []string{"merge-queue"}}
	look("as it should be", 0)
	x.protect(off)
	look("off", 1)
	x.protect(on)
	look("on", 2)
	x.protect(off)
	look("off again", 3)
	x.protect(on)
	look("on again", 4)
	for i, is := range x.issues() {
		if !strings.Contains(is, "protection of main changed") || !strings.Contains(is, "@bruce") || strings.Contains(is, "doesn't require the queue's status") != (i%2 == 0) {
			t.Errorf("%d: %s", i, is)
		}
	}
}

// mute is a forge that takes no issue.
type mute struct{ Forge }

func (mute) OpenIssue(ctx context.Context, repo, title, body string) error {
	return fmt.Errorf("502 bad gateway")
}

// What the forge didn't take is told once it does, after a restart too: a change of the protection,
// and a commit the queue didn't let in. That one is told again when the branch comes back to it.
func TestWhatCouldntBeToldIsToldLater(t *testing.T) {
	x := newFx(t)
	ctx := context.Background()
	push := func(name string) string {
		t.Helper()
		x.raw("bruce", "POST", "/repos/"+x.repo+"/contents/"+name, map[string]any{"branch": "main", "message": name, "content": "eA=="}, nil)
		sha, err := x.as["bruce"].Head(ctx, x.repo, "main")
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	x.protect(map[string]any{"enable_push": true, "apply_to_admins": false})
	if err := x.q.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	told := x.issues() // the queue's account may push, or not: whatever the first look says of that
	x.q.F = mute{x.as[account]}
	x.protect(map[string]any{"enable_status_check": false, "status_check_contexts": []string{}})
	out := push("past.txt")
	for range 3 {
		if err := x.q.Tick(ctx); err == nil || !strings.Contains(err.Error(), "can't tell yet") {
			t.Fatalf("it isn't said that nobody could be told: %v", err)
		}
	}
	if _, shown := x.q.Snapshot(); !strings.Contains(shown, "can't tell yet") {
		t.Fatalf("the page doesn't say it: %q", shown)
	}
	x.q = x.queue(t.TempDir()) // a new process, to which the forge answers
	for range 2 {
		if err := x.q.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	is := x.issues()[len(told):]
	if len(is) != 2 || !strings.Contains(is[0], "moved outside the queue, to "+short(out)) || !strings.Contains(is[1], "protection of main changed") {
		t.Fatalf("told: %v", is)
	}
	// The branch goes to another commit and back to that one: both moves are told.
	push("more.txt")
	if err := x.q.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	x.raw("bruce", "DELETE", "/repos/"+x.repo+"/branch_protections/main", nil, nil) // with it, nobody moves main back
	g := x.q.G.(*gitx.Git)
	back := *g
	back.Token, back.Fork = x.tok["bruce"], g.Base
	if err := back.Push(ctx, out, "main"); err != nil {
		t.Fatal(err)
	}
	if err := x.q.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, i := range x.issues() {
		if strings.Contains(i, "moved outside the queue, to "+short(out)) {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("told %d times of the move to %s, not twice: %v", n, short(out), x.issues())
	}
}

// One that leaves says so on its status, which else still says that it is being checked.
func TestOneThatLeavesSaysSoOnItsStatus(t *testing.T) {
	x := newFx(t)
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	x.late = map[int64]bool{a: true}
	x.until("checking", func() bool { e, ok := x.entry(a); return ok && e.Trial != "" })
	x.raw("aae-merge", "DELETE", fmt.Sprintf("/repos/%s/pulls/%d/merge", x.repo, a), nil, nil)
	x.until("out", func() bool { _, ok := x.entry(a); return !ok })
	st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(a).Head)
	if s := st["merge-queue"]; err != nil || s.State != "pending" || !strings.HasPrefix(s.Description, "left the merge queue: its merge is no longer asked for") {
		t.Fatalf("%v: %s %q", err, s.State, s.Description)
	}
}

// unreadable is a forge that can't say anything of one pull request's schedule.
type unreadable struct {
	Forge
	n int64
}

func (u *unreadable) Scheduled(ctx context.Context, repo string, n int64) (bool, string, time.Time, error) {
	if n == u.n {
		return false, "", time.Time{}, fmt.Errorf("500 the forge can't say")
	}
	return u.Forge.Scheduled(ctx, repo, n)
}

// One in the queue that can't be read is left as it is for the look, and the one ahead of it
// still merges; one the forge no longer has leaves, and the one behind it merges.
func TestOneThatCantBeReadDoesntStopTheOthers(t *testing.T) {
	x := newFx(t)
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	b := x.pr("b", map[string]string{"b.txt": "b\n", "SILENT": "x\n"}, true)
	c := x.pr("c", map[string]string{"c.txt": "c\n"}, true)
	x.until("all three in", func() bool { _, ok := x.entry(c); return ok })
	x.q.F = &unreadable{Forge: x.as[account], n: b}
	x.until("#a merged, #b unreadable", func() bool { return x.pull(a).Merged })
	if _, ok := x.entry(b); !ok {
		t.Fatal("#b, which couldn't be read, was taken out")
	}
	x.q.F = x.as[account]
	x.raw("bruce", "DELETE", fmt.Sprintf("/repos/%s/issues/%d", x.repo, b), nil, nil)
	x.until("#c merged", func() bool { return x.pull(c).Merged })
	if g, ok := x.gone(b); !ok || !strings.Contains(g.Why, "gone from the forge") {
		t.Fatalf("#b: %+v", g)
	}
}

// unapproved is a forge that can't say whether one pull request is still approved.
type unapproved struct {
	Forge
	n int64
}

func (u *unapproved) Reviews(ctx context.Context, repo string, n int64) ([]forge.Review, error) {
	if n == u.n {
		return nil, fmt.Errorf("500 the forge can't say")
	}
	return u.Forge.Reviews(ctx, repo, n)
}

// A front that passed is let go only in a look that read its standing: what wasn't read (an
// approval taken back, a review asking for changes) may be what stops it.
func TestAPassedFrontWhoseStandingCantBeReadWaits(t *testing.T) {
	x := newFx(t)
	a := x.pr("a", map[string]string{"a.txt": "a\n"}, true)
	x.until("#a in", func() bool { _, ok := x.entry(a); return ok })
	x.q.F = &unapproved{Forge: x.as[account], n: a}
	x.until("#a passed", func() bool { e, _ := x.entry(a); return e.Passed })
	for range 3 {
		if err := x.q.Tick(context.Background()); err == nil {
			t.Fatal("a look that couldn't read #a said nothing")
		}
	}
	if e, _ := x.entry(a); !e.Released.IsZero() || x.pull(a).Merged {
		t.Fatalf("#a let go unread: %+v", e)
	}
	x.q.F = x.as[account]
	x.until("#a merged", func() bool { return x.pull(a).Merged })
}

// review gives a verdict as who, on a commit ("": the newest).
func (x *fx) review(who string, n int64, event, commit, body string) {
	x.t.Helper()
	x.raw(who, "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", x.repo, n), map[string]string{"event": event, "commit_id": commit, "body": body}, nil)
	if event == "REQUEST_CHANGES" {
		time.Sleep(1100 * time.Millisecond) // the forge's times are by the second: what the test does next comes after it
	}
}

// blocks has the branch's protection block on rejected reviews, and the queue told of it or not.
func (x *fx) blocks(told bool) {
	x.t.Helper()
	x.protect(map[string]any{"block_on_rejected_reviews": true})
	x.q.C.Blocks = told
}

// protect changes the protection of main.
func (x *fx) protect(how map[string]any) {
	x.t.Helper()
	x.raw("bruce", "PATCH", "/repos/"+x.repo+"/branch_protections/main", how, nil)
}

// checksOf are the check pull requests opened of one so far, closed ones too.
func (x *fx) checksOf(n int64) int {
	x.t.Helper()
	var ps []struct {
		Title string `json:"title"`
	}
	x.raw("bruce", "GET", "/repos/"+x.repo+"/pulls?state=all&limit=50", nil, &ps)
	c := 0
	for _, p := range ps {
		if strings.HasPrefix(p.Title, fmt.Sprintf("merge-queue check of #%d ", n)) {
			c++
		}
	}
	return c
}

// isHeld: three looks at one whose merge is asked for don't take it in nor check it, and it is said
// on it so many times, last by the queue's status, in these words.
func (x *fx) isHeld(n int64, times int, words ...string) {
	x.t.Helper()
	before := x.checksOf(n)
	for range 3 {
		if err := x.q.Tick(context.Background()); err != nil {
			x.t.Fatal(err)
		}
		if e, in := x.entry(n); in {
			x.t.Fatalf("#%d joined: %+v", n, e)
		}
	}
	if c := x.checksOf(n); c != before {
		x.t.Fatalf("#%d was checked: %d checks, %d before", n, c, before)
	}
	said := x.comments(n)
	if c := strings.Count(said, "Not in the merge queue: ann's request for changes"); c != times {
		x.t.Fatalf("said %d times, not %d:\n%s", c, times, said)
	}
	for _, w := range words {
		if !strings.Contains(said, w) {
			x.t.Fatalf("not said: %q, in:\n%s", w, said)
		}
	}
	st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(n).Head)
	if s := st["merge-queue"]; err != nil || s.State != "failure" || !strings.Contains(s.Description, "ann's request for changes") {
		x.t.Fatalf("its status: %+v (%v)", s, err)
	}
}

// official says how the forge has ann's request for changes.
func (x *fx) official(n int64) (official, stale bool) {
	x.t.Helper()
	rs, err := x.as["bruce"].Reviews(context.Background(), x.repo, n)
	if err != nil {
		x.t.Fatal(err)
	}
	for _, r := range rs {
		if r.User == "ann" && !r.Approves {
			return r.Official, r.Stale
		}
	}
	return false, false
}

// A person asked for changes, the author mended it, the reviewer approved the mend and its merge
// was asked for: that settles the request, though the forge still counts it, and it merges on its
// one check (AAE's t-3405, Bruce: "The reviewer and the judge do").
func TestAMendSettlesARequestForChanges(t *testing.T) {
	x := newFx(t)
	m := x.pr("m", map[string]string{"m.txt": "m\n"}, false)
	x.review("ann", m, "REQUEST_CHANGES", "", "not like this")
	x.push(m, "m", "mended.txt", "mended\n")
	x.approve(m)
	if official, stale := x.official(m); !official || !stale {
		t.Fatalf("the forge has ann's request official %v, stale %v: a push ended it, and this shows nothing", official, stale)
	}
	x.schedule(m)
	x.until("#m merged", func() bool { return x.pull(m).Merged })
	if c := x.checksOf(m); c != 1 {
		t.Fatalf("%d checks", c)
	}
	if said := x.comments(m); strings.Contains(said, "Not in the merge queue") {
		t.Fatal(said)
	}
}

// Its branch updated from main, one keeps its approval on the forge's page, and the queue wants one of the new commit: that is
// said, once, after a while, and the approval alone then lets it in (Bruce's #2062 of AAE, 2026-12-29: nothing said why it waited).
func TestOneWhoseApprovalIsOfAnOlderCommitIsToldSo(t *testing.T) {
	x := newFx(t)
	u := x.pr("u", map[string]string{"u.txt": "u\n"}, false)
	never := x.pr("never", map[string]string{"n.txt": "n\n"}, false)
	x.mainGets("other.txt", "other\n")
	old := x.pull(u).Head
	x.raw("aae-dev", "POST", fmt.Sprintf("/repos/%s/pulls/%d/update", x.repo, u), map[string]any{}, nil)
	x.pushed(u)
	head := x.pull(u).Head
	if head == old {
		t.Fatal("the update made no commit")
	}
	x.schedule(u)
	looks := func() {
		t.Helper()
		for range 3 {
			if err := x.q.Tick(context.Background()); err != nil {
				t.Fatal(err)
			}
			if e, in := x.entry(u); in {
				t.Fatalf("it joined, with no approval of %s: %+v", head, e)
			}
		}
	}
	const said = "Not in the merge queue: its newest commit"
	x.q.C.ApproveIn = time.Hour
	looks()
	if c := x.comments(u); strings.Contains(c, said) {
		t.Fatalf("said at once: %s", c)
	}
	x.q.C.ApproveIn = time.Millisecond
	looks()
	c := x.comments(u)
	if strings.Count(c, said) != 1 || !strings.Contains(c, "aae-review approved "+short(old)) || !strings.Contains(c, short(head)) {
		t.Fatalf("said: %s", c)
	}
	if s := x.queueStatus(u); s != "pending" {
		t.Fatalf("its status: %q", s)
	}
	x.approve(u)
	x.until("#u merged", func() bool { return x.pull(u).Merged })
	// One whose merge nobody asked for is told nothing.
	x.push(never, "never", "more.txt", "more\n")
	if err := x.q.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := x.comments(never); strings.Contains(c, said) {
		t.Fatalf("told, with no merge asked for: %s", c)
	}
}

// Where the approval of an older commit isn't what it lacks, nobody is told that it is.
func TestOnlyOneThatLacksAnApprovalIsToldSo(t *testing.T) {
	x := newFx(t)
	x.q.C.ApproveIn = time.Millisecond
	// Its newest commit was approved, and that was taken back.
	back := x.pr("back", map[string]string{"b.txt": "b\n"}, false)
	x.push(back, "back", "more.txt", "more\n")
	x.approve(back)
	x.raw("bruce", "POST", fmt.Sprintf("/repos/%s/pulls/%d/requested_reviewers", x.repo, back), map[string]any{"reviewers": []string{"aae-review"}}, nil)
	// Whoever approved an older one has asked for changes since.
	no := x.pr("no", map[string]string{"n.txt": "n\n"}, false)
	x.review("aae-review", no, "REQUEST_CHANGES", "", "not like this")
	x.push(no, "no", "mend.txt", "mend\n")
	x.schedule(back)
	x.schedule(no)
	for range 3 {
		if err := x.q.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int64{back, no} {
		if _, in := x.entry(n); in {
			t.Errorf("#%d joined", n)
		}
		if c := x.comments(n); strings.Contains(c, "needs an approval") {
			t.Errorf("#%d: %s", n, c)
		}
	}
}

// Of the newest commit, a request for changes holds it, whoever else approves that commit. It is
// said whose it is, once for each asking; the same person's approval lets it join by itself.
func TestARequestForChangesHoldsItsCommit(t *testing.T) {
	x := newFx(t)
	h := x.pr("h", map[string]string{"h.txt": "h\n"}, false)
	x.review("ann", h, "REQUEST_CHANGES", "", "not like this")
	x.approve(h)
	x.schedule(h)
	x.isHeld(h, 1, "ann asked for changes to this very commit")
	x.again(h)
	x.isHeld(h, 2)
	x.review("ann", h, "APPROVED", "", "it is fine after all")
	x.until("#h merged", func() bool { return x.pull(h).Merged })
}

// Given after the merge was asked for, a request for changes ends its stay, though it is of an older
// commit (the page it was written on hadn't the newest): whoever approved this one hadn't seen it. Mended
// again, it goes in.
func TestARequestForChangesAfterTheMergeWasAskedForHoldsIt(t *testing.T) {
	x := newFx(t)
	l := x.pr("l", map[string]string{"SILENT": "x\n"}, false)
	seen := x.pull(l).Head
	x.push(l, "l", "more.txt", "more\n")
	x.approve(l)
	x.schedule(l)
	x.until("#l is checked", func() bool { e, _ := x.entry(l); return e.Check != 0 })
	time.Sleep(1100 * time.Millisecond)
	x.review("ann", l, "REQUEST_CHANGES", seen, "wait")
	x.isHeld(l, 1, "after this commit was approved")
	if g, ok := x.gone(l); !ok || !strings.Contains(g.Why, "ann's request for changes") {
		t.Fatalf("it left: %+v", g)
	}
	time.Sleep(1100 * time.Millisecond)
	x.push(l, "l", "mended.txt", "mended\n")
	x.approve(l)
	x.again(l)
	x.q.Tick(context.Background())
	if _, in := x.entry(l); !in {
		t.Fatal("mended and asked for again, it didn't join")
	}
}

// sendFromThePage sends who's draft review of an older commit as the forge's own page does, opened
// at that commit: it stays of that commit (the API moves it to the newest).
func (x *fx) sendFromThePage(who string, n int64, commit, body string) {
	x.t.Helper()
	const password = "only-for-this-test-1"
	x.raw("bruce", "PATCH", "/admin/users/"+who, map[string]any{"login_name": who, "source_id": 0, "password": password}, nil)
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	for _, f := range []struct {
		path string
		form url.Values
	}{
		{"/user/login", url.Values{"user_name": {who}, "password": {password}}},
		{fmt.Sprintf("/%s/pulls/%d/files/reviews/submit", x.repo, n), url.Values{"type": {"reject"}, "content": {body}, "commit_id": {commit}}},
	} {
		resp, err := hc.PostForm(x.url+f.path, f.form)
		if err != nil {
			x.t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			x.t.Fatalf("%s: %s", f.path, resp.Status)
		}
	}
	rs, err := x.as["bruce"].Reviews(context.Background(), x.repo, n)
	if i := slices.IndexFunc(rs, func(r forge.Review) bool { return r.User == who && !r.Approves && r.Commit == commit }); err != nil || i < 0 {
		x.t.Fatalf("not sent as of %s: %+v %v", commit, rs, err)
	}
}

// So does one begun before all that and sent after it: with line comments, the forge has a review's
// submitted_at from the first of them.
func TestARequestForChangesCountsFromWhenItWasSent(t *testing.T) {
	x := newFx(t)
	d := x.pr("d", map[string]string{"SILENT": "x\n", "d.txt": "d\n"}, false)
	seen := x.pull(d).Head
	x.raw("ann", "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", x.repo, d), map[string]any{"event": "PENDING", "body": "wait", "commit_id": seen, "comments": []map[string]any{{"path": "d.txt", "new_position": 1, "body": "why?"}}}, nil)
	time.Sleep(1100 * time.Millisecond)
	x.push(d, "d", "more.txt", "more\n")
	x.approve(d)
	x.schedule(d)
	x.until("#d in, a draft holding nothing", func() bool { _, ok := x.entry(d); return ok })
	time.Sleep(1100 * time.Millisecond)
	x.sendFromThePage("ann", d, seen, "wait")
	x.isHeld(d, 1, "after this commit was approved")
}

// Given after the newest commit was approved, and before its merge is asked for, it holds too: the
// one who approved hadn't seen it. That the same account approves once more (AAE's judge, posted as
// its reviewer), which dismisses its first approval, changes nothing.
func TestARequestForChangesAfterTheApprovalHoldsIt(t *testing.T) {
	x := newFx(t)
	g := x.pr("g", map[string]string{"g.txt": "g\n"}, false)
	seen := x.pull(g).Head
	x.push(g, "g", "more.txt", "more\n")
	x.approve(g)
	time.Sleep(1100 * time.Millisecond)
	x.review("ann", g, "REQUEST_CHANGES", seen, "wait")
	time.Sleep(1100 * time.Millisecond)
	x.approve(g)
	x.schedule(g)
	x.isHeld(g, 1, "after this commit was approved")
}

// One given once it was let go stops it while the forge hasn't merged it: its status is taken back.
func TestARequestForChangesStopsOneLetGo(t *testing.T) {
	x := newFx(t)
	x.blocks(false) // so that the forge doesn't merge it at once
	r := x.pr("r", map[string]string{"r.txt": "r\n"}, false)
	x.review("ann", r, "REQUEST_CHANGES", "", "not like this")
	x.push(r, "r", "mended.txt", "mended\n")
	x.approve(r)
	x.schedule(r)
	x.until("#r let go", func() bool { e, _ := x.entry(r); return !e.Released.IsZero() })
	x.q.Tick(context.Background())
	if _, in := x.entry(r); !in {
		t.Fatalf("stopped by a request that was settled: %s", x.comments(r))
	}
	time.Sleep(1100 * time.Millisecond)
	x.review("ann", r, "REQUEST_CHANGES", "", "nor like this")
	x.until("#r stopped", func() bool { _, in := x.entry(r); return !in })
	st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(r).Head)
	if s := st["merge-queue"]; err != nil || s.State != "failure" || !strings.Contains(s.Description, "ann's request for changes") || x.pull(r).Merged {
		t.Fatalf("%+v %v", s, err)
	}
}

// Asking whoever approved it for their review again takes their approval back on the forge, which merges it no more. It
// leaves then, from its place or let go already, and those behind it needn't wait for the forge's time to run out.
func TestAnApprovalTakenBackByAskingAgain(t *testing.T) {
	for _, c := range []struct {
		name, status string
		letGo        bool
	}{{"in its place", "pending", false}, {"let go", "failure", true}} {
		t.Run(c.name, func(t *testing.T) {
			x := newFx(t)
			x.blocks(false) // so that the forge doesn't merge it at once
			x.q.C.Release = time.Hour
			r := x.pr("r", map[string]string{"r.txt": "r\n"}, false)
			x.review("ann", r, "REQUEST_CHANGES", "", "not like this")
			x.push(r, "r", "mended.txt", "mended\n")
			x.approve(r)
			x.schedule(r)
			x.until("#r in", func() bool { e, in := x.entry(r); return in && (!c.letGo || !e.Released.IsZero()) })
			x.raw("aae-dev", "POST", fmt.Sprintf("/repos/%s/pulls/%d/requested_reviewers", x.repo, r), map[string]any{"reviewers": []string{"aae-review"}}, nil)
			x.until("#r out", func() bool { _, in := x.entry(r); return !in })
			st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(r).Head)
			if s := st["merge-queue"]; err != nil || s.State != c.status || !strings.Contains(s.Description, "its approval is no longer there") || x.pull(r).Merged {
				t.Fatalf("%+v %v", s, err)
			}
		})
	}
}

// deaf is a forge that takes no status but success while it is on.
type deaf struct {
	Forge
	on      bool
	refused int
	let     int // how often it took success
}

func (d *deaf) SetStatus(ctx context.Context, repo, sha string, s forge.Status) error {
	if d.on && s.State != "success" {
		d.refused++
		return fmt.Errorf("502 the forge is away")
	}
	if s.State == "success" {
		d.let++
	}
	return d.Forge.SetStatus(ctx, repo, sha, s)
}

// One let go is out of the queue only once the status that lets the forge merge it is taken back,
// whatever takes it out; a call that fails is made again at the next look. Else the forge could merge it later, past the queue.
func TestOneLetGoStaysUntilItsStatusIsTakenBack(t *testing.T) {
	for _, c := range []struct {
		name string
		wait time.Duration                   // how long the forge may take to merge it
		out  func(x *fx, r int64)            // what takes it out
		then func(x *fx, r int64, st string) // it is out, with the status st
	}{
		{"stopped", time.Hour, func(x *fx, r int64) {
			time.Sleep(1100 * time.Millisecond)
			x.review("ann", r, "REQUEST_CHANGES", "", "nor like this")
		}, nil},
		{"not merged in time", 2 * time.Second, func(*fx, int64) {}, nil},
		// The forge keeps the request to merge of one that is closed: opened again, and free to merge, it would.
		{"closed", time.Hour, func(x *fx, r int64) { x.state(r, "closed") }, func(x *fx, r int64, st string) {
			x.state(r, "open")
			x.review("ann", r, "APPROVED", "", "it is fine after all")
			x.staysOut(r)
			if x.pull(r).Merged || st != "pending" {
				t.Fatalf("merged past the queue: %v, status %s", x.pull(r).Merged, st)
			}
		}},
		// It is no more let go once the branch has moved, but the forge still has the status.
		{"failed on a branch that moved", time.Hour, func(x *fx, r int64) {
			x.moveMain(map[string]string{"FAIL": "x\n"})
		}, nil},
		// It passes once more on the new main while it is on its way out, and isn't let go again.
		{"closed on a branch that moved", time.Hour, func(x *fx, r int64) {
			x.moveMain(map[string]string{"o.txt": "o\n"})
			x.state(r, "closed")
		}, func(x *fx, r int64, st string) {
			if st != "pending" {
				t.Fatalf("it left with %s", st)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newFx(t)
			x.blocks(false) // so that the forge doesn't merge it at once
			x.q.C.Release = c.wait
			d := &deaf{Forge: x.as[account]}
			x.q.F = d
			r := x.pr("r", map[string]string{"r.txt": "r\n"}, false)
			x.review("ann", r, "REQUEST_CHANGES", "", "not like this")
			x.push(r, "r", "mended.txt", "mended\n")
			x.approve(r)
			x.schedule(r)
			x.until("#r let go", func() bool { e, _ := x.entry(r); return !e.Released.IsZero() })
			d.on = true
			c.out(x, r)
			for range 6 {
				x.q.Tick(context.Background())
				x.ci()
				time.Sleep(time.Second)
			}
			if _, in := x.entry(r); !in || d.refused < 2 || strings.Contains(x.comments(r), "Left the merge queue") {
				t.Fatalf("it left with the status that lets it merge (in the queue: %v, %d calls refused): %s", in, d.refused, x.comments(r))
			}
			if d.let != 1 {
				t.Fatalf("on its way out, it was let go again (%d times in all)", d.let)
			}
			d.on = false
			x.until("#r out", func() bool { _, in := x.entry(r); return !in })
			st, err := x.as["bruce"].Statuses(context.Background(), x.repo, x.pull(r).Head)
			if err != nil || st["merge-queue"].State == "success" {
				t.Fatalf("%+v %v", st, err)
			}
			if c.then != nil {
				c.then(x, r, st["merge-queue"].State)
			} else if n := strings.Count(x.comments(r), "Left the merge queue"); n != 1 || st["merge-queue"].State != "failure" {
				t.Fatalf("said %d times: %+v", n, st)
			}
		})
	}
}

// moveMain merges a pull request with these files past the queue.
func (x *fx) moveMain(files map[string]string) {
	x.t.Helper()
	o := x.pr("o", files, false)
	x.past(o)
}

// state closes a pull request, or opens it again.
func (x *fx) state(n int64, to string) {
	x.t.Helper()
	x.raw("bruce", "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", x.repo, n), map[string]string{"state": to}, nil)
}

// Where the protection blocks on rejected reviews, the forge refuses the merge for one of an older
// commit too. The queue, told so, keeps it out: no check is spent on it.
func TestWhereTheForgeBlocksOnThemNoCheckIsSpent(t *testing.T) {
	x := newFx(t)
	x.blocks(true)
	b := x.pr("b", map[string]string{"b.txt": "b\n"}, false)
	x.review("ann", b, "REQUEST_CHANGES", "", "not like this")
	x.push(b, "b", "mended.txt", "mended\n")
	x.approve(b)
	x.schedule(b)
	x.isHeld(b, 1, "the forge wouldn't merge this one", "Only ann settles it")
	if c := x.checksOf(b); c != 0 {
		t.Fatalf("%d checks were spent on it", c)
	}
	x.review("ann", b, "APPROVED", "", "yes")
	x.until("#b merged", func() bool { return x.pull(b).Merged })
}

// Not told that it blocks, the queue lets one go that the forge then doesn't merge: it says whose
// request for changes the forge still counts.
func TestOneTheForgeDoesntMergeSaysWhoseRequestItCounts(t *testing.T) {
	x := newFx(t)
	x.blocks(false)
	x.q.C.Release = 5 * time.Second
	u := x.pr("u", map[string]string{"u.txt": "u\n"}, false)
	x.review("ann", u, "REQUEST_CHANGES", "", "not like this")
	x.push(u, "u", "mended.txt", "mended\n")
	x.approve(u)
	x.schedule(u)
	x.until("#u let go of", func() bool { _, ok := x.gone(u); return ok })
	if g, _ := x.gone(u); x.pull(u).Merged || !strings.Contains(g.Why, "still counts ann's request for changes") || !strings.Contains(x.comments(u), "block_on_rejected_reviews") {
		t.Fatalf("%+v\n%s", g, x.comments(u))
	}
}

// Every review is read, whatever the forge leaves out of a page: here somebody's unsent draft, which
// leaves the first of two pages one short, with a request for changes on the second (t-2459).
func TestARequestForChangesIsSeenAmongManyReviews(t *testing.T) {
	x := newFx(t)
	r := x.pr("r", map[string]string{"r.txt": "r\n"}, false)
	x.raw("bruce", "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", x.repo, r), map[string]any{"body": "a draft",
		"comments": []map[string]any{{"path": "r.txt", "new_position": 1, "body": "hm"}}}, nil)
	for i := range 50 {
		x.review("aae-dev", r, "COMMENT", "", fmt.Sprint("note ", i))
	}
	x.review("ann", r, "REQUEST_CHANGES", "", "not like this")
	var page []any
	x.raw(account, "GET", fmt.Sprintf("/repos/%s/pulls/%d/reviews?limit=50&page=1", x.repo, r), nil, &page)
	if len(page) >= 50 {
		t.Fatalf("page 1 has %d reviews: the forge hides nothing here, and this shows nothing", len(page))
	}
	x.schedule(r)
	x.isHeld(r, 1)
}
