// Package queue is the merge queue's loop: one ordered list for each protected branch, and
// what moves it on (docs/design.md).
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"git.8bitcloud.com/bruce/merge-queue/internal/forge"
	"git.8bitcloud.com/bruce/merge-queue/internal/gitx"
)

// Forge is what the queue asks of the forge (forge.Forgejo).
type Forge interface {
	Head(ctx context.Context, repo, branch string) (string, error)
	OpenPulls(ctx context.Context, repo, base string) ([]forge.Pull, error)
	Pull(ctx context.Context, repo string, n int64) (forge.Pull, error)
	Scheduled(ctx context.Context, repo string, n int64) (bool, string, time.Time, error)
	Shown(ctx context.Context, repo string, n int64, commit string, approvals []int64) (forge.Shown, error)
	Yes(ctx context.Context, repo string, n int64, who string, rs []forge.Review) (string, time.Time, error)
	Reviews(ctx context.Context, repo string, n int64) ([]forge.Review, error)
	Statuses(ctx context.Context, repo, sha string) (map[string]forge.Status, error)
	SetStatus(ctx context.Context, repo, sha string, s forge.Status) error
	OpenPull(ctx context.Context, repo, head, base, title, body string) (int64, error)
	ClosePull(ctx context.Context, repo string, n int64) error
	ReopenPull(ctx context.Context, repo string, n int64) error
	Comment(ctx context.Context, repo string, n int64, text string) error
	OpenIssue(ctx context.Context, repo, title, body string) error
	FailureLog(ctx context.Context, repo, sha string) (string, error)
	Rule(ctx context.Context, repo, branch string) (forge.Rule, error)
}

// Git is what the queue asks of git (gitx.Git).
type Git interface {
	Fetch(ctx context.Context, branch string, pulls ...int64) error
	Has(ctx context.Context, sha string) (bool, error)
	Tree(ctx context.Context, sha string) (string, error)
	Rev(ctx context.Context, ref string) (string, error)
	Changes(ctx context.Context, sha string, paths []string) (bool, error)
	Parted(ctx context.Context, on, head string) (base string, at time.Time, err error)
	Same(ctx context.Context, base, commit, sha string, paths []string) (bool, error)
	Bring(ctx context.Context, sha string) (bool, error)
	Merge(ctx context.Context, on, head, message string) (sha, tree string, conflict bool, err error)
	Push(ctx context.Context, sha, branch string) error
	Delete(ctx context.Context, branch string) error
}

// Config is one queue's.
type Config struct {
	Repo      string   `json:"repo"`       // owner/name
	Branch    string   `json:"branch"`     // the protected branch, main
	ForkOwner string   `json:"fork_owner"` // the trials account, whose fork holds the trial branches (D7)
	Checks    []string `json:"checks"`     // the statuses a trial must pass: pr / check (pull_request_target)
	// Statuses that only a trial whose own pull request changes one of their paths must pass (design.md D11).
	ChecksIf []CheckIf `json:"checks_if_changed"`
	// What goes in only with one person's approval, whoever else approved it (design.md D12).
	Guards    []Guard       `json:"approval_if_changed"`
	Approvers []string      `json:"approvers"` // whose approvals count
	Approvals int           `json:"approvals"` // how many are needed
	AtOnce    int           `json:"at_once"`   // how many trials are checked at once
	Timeout   time.Duration `json:"-"`         // how long a trial's check may give no result
	Release   time.Duration `json:"-"`         // how long the forge may take to merge one let go; 0: releaseWait
	Margin    time.Duration `json:"-"`         // how long before a commit came the branch must have stood where they part; 0: partedMargin (design.md D13)
	ApproveIn time.Duration `json:"-"`         // how long one may lack its approval before that is said; 0: unapprovedWait
	Context   string        `json:"context"`   // the queue's own status: merge-queue
	Tell      string        `json:"tell"`      // who is told of what went round the queue
	Page      string        `json:"page"`      // the queue's page, for links
	// The branch's protection has block_on_rejected_reviews, which the queue's account may not
	// read: then no push settles a request for changes (reviews.go).
	Blocks bool `json:"block_on_rejected_reviews"`
}

// CheckIf is a check needed only where a pull request changes something at one of the paths, each
// a file or a directory with all in it, from the repository's top.
type CheckIf struct {
	Check string   `json:"check"`
	Paths []string `json:"paths"`
	// How long it may give no result, such as 3h: one that needs a rare machine waits for it longer. Empty: Timeout.
	Timeout string `json:"timeout"`
}

// Guard is what only By lets in: a change, as it merges, at one of the paths, each as CheckIf's.
type Guard struct {
	By    string   `json:"by"`
	Paths []string `json:"paths"`
}

func (c Config) release() time.Duration {
	if c.Release == 0 {
		return releaseWait
	}
	return c.Release
}

func (c Config) margin() time.Duration {
	if c.Margin == 0 {
		return partedMargin
	}
	return c.Margin
}

func (c Config) approveIn() time.Duration {
	if c.ApproveIn == 0 {
		return unapprovedWait
	}
	return c.ApproveIn
}

// sound: the queue holds something back. With no Checks every trial passes unchecked, and with no Approvals one that
// nobody approved joins; with fewer Approvers than Approvals nothing ever would.
// And each path of ChecksIf and Guards can match. A pattern (the forge's own `paths` takes them) is a name that no
// file has, so its check, or approval, would never be asked for, and nobody would hear of it.
func (c Config) sound() error {
	who := map[string]bool{} // as weigh counts them: each once, however written
	for _, a := range c.Approvers {
		who[strings.ToLower(a)] = true
	}
	switch {
	case len(c.Checks) == 0:
		return errors.New("checks: none is named, so everything would go in unchecked")
	case c.Approvals < 1:
		return fmt.Errorf("approvals: %d, so what nobody approved would go in: at least 1", c.Approvals)
	case len(who) < c.Approvals:
		return fmt.Errorf("approvers: %d named, for %d approvals: nothing could ever go in", len(who), c.Approvals)
	}
	match := func(what string, paths []string) error {
		for _, p := range paths {
			if p == "" || strings.ContainsAny(p, "*?[!\\") || path.Clean(p) != p || path.IsAbs(p) || p == "." || strings.HasPrefix(p, "..") {
				return fmt.Errorf("%s: %q is no file or directory as git names it from the top, such as deploy/machine (no pattern, no slash at either end)", what, p)
			}
		}
		return nil
	}
	for _, i := range c.ChecksIf {
		if i.Check == "" || len(i.Paths) == 0 {
			return fmt.Errorf("checks_if_changed: a check and its paths, both: %+v", i)
		}
		if i.Timeout != "" {
			if d, err := time.ParseDuration(i.Timeout); err != nil || d <= 0 {
				return fmt.Errorf("checks_if_changed: %s: %q is no time, such as 3h", i.Check, i.Timeout)
			}
		}
		if err := match("checks_if_changed: "+i.Check, i.Paths); err != nil {
			return err
		}
	}
	for _, g := range c.Guards {
		if g.By == "" || len(g.Paths) == 0 {
			return fmt.Errorf("approval_if_changed: whose approval and the paths, both: %+v", g)
		}
		if err := match("approval_if_changed: "+g.By, g.Paths); err != nil {
			return err
		}
	}
	return nil
}

// Entry is a pull request in the queue.
type Entry struct {
	Number   int64     `json:"number"`
	Title    string    `json:"title"`
	URL      string    `json:"url"`
	Head     string    `json:"head"`
	By       string    `json:"by"` // who asked for its merge
	Joined   time.Time `json:"joined"`
	Check    int64     `json:"check,omitempty"`   // its check's pull request (from the fork's trial branch)
	Trial    string    `json:"trial,omitempty"`   // the commit checked: what is ahead, and it, merged
	Tree     string    `json:"tree,omitempty"`    // the trial's tree
	OnTree   string    `json:"on_tree,omitempty"` // the tree it was made on
	Pushed   time.Time `json:"pushed,omitempty"`
	Untaken  time.Time `json:"untaken,omitempty"` // since when the forge's own copy of it was seen at another commit than Head (untaken)
	Retried  bool      `json:"retried,omitempty"` // its check was started again once for want of a result
	Passed   bool      `json:"passed,omitempty"`
	Held     string    `json:"held,omitempty"`     // what went wrong with its trial, while one ahead that is in it hasn't passed (held)
	Released time.Time `json:"released,omitempty"` // its status set: the forge merges it
	Said     string    `json:"said,omitempty"`     // the status text last set on it
	// The forge has, or may have, the queue's success on Head, so could merge it at any time. From
	// before it is set until another status is taken in its place: longer than Released, which a
	// move of the branch ends. While it stands, the entry doesn't leave (takeBack).
	Green bool     `json:"green,omitempty"`
	LetBy []string `json:"let_by,omitempty"` // whose own approval it is let go on, for what only they let in (guarded)
}

// Gone is one that left the queue.
type Gone struct {
	Number int64     `json:"number"`
	Title  string    `json:"title"`
	Head   string    `json:"head"`
	Result string    `json:"result"` // merged, failed, conflict, left, override
	Why    string    `json:"why"`
	Merge  string    `json:"merge,omitempty"`
	At     time.Time `json:"at"`
}

// State is what is kept on disk.
type State struct {
	Repo     string               `json:"repo"`
	Branch   string               `json:"branch"`
	Main     string               `json:"main"`      // the branch's commit the trials are made on
	MainTree string               `json:"main_tree"` // its tree
	Entries  []Entry              `json:"entries"`
	Gone     []Gone               `json:"gone"`
	Failed   map[string]time.Time `json:"failed,omitempty"` // number@head: when it failed; it joins again only when asked again after
	Told     map[string]bool      `json:"told,omitempty"`   // what was said on pull requests that don't join, once each (sayAgainst, sayUnapproved)
	Untold   []Notice             `json:"untold,omitempty"` // what is still to be said on the forge, oldest first
	Rule     string               `json:"rule,omitempty"`   // the branch's protection, as last seen (forge.Rule.String)
}

// Notice is what is to be said on the forge: an issue to be opened for Tell (REQ-10) or, with a Number,
// a comment on that pull request, then a status on its head (REQ-4). It is kept until the forge has taken it (tell).
type Notice struct {
	Title  string        `json:"title"` // of a pull request's: what it says, for the journal and the page
	Body   string        `json:"body"`  // of a pull request's: empty once the comment is there
	Number int64         `json:"number,omitempty"`
	Head   string        `json:"head,omitempty"`
	Status *forge.Status `json:"status,omitempty"`
}

const goneKept = 50

// releaseWait is how long the forge may take to merge one whose status says it passed.
const releaseWait = 15 * time.Minute

// takenWait is how long the forge may take to bring its own copy of a pull request to its newest commit: after a push
// a second or two. Nothing behind it is tried meanwhile.
const takenWait = time.Minute

// partedMargin: the forge dates a merge, and the branch has it up to 5 s later; of 1,000 honest merges the one
// quickest after the merge that it had taken in came 12 s after (AAE t-4757, 2026-12-27).
const partedMargin = 10 * time.Second

// Queue is one branch's.
type Queue struct {
	C Config
	F Forge // the queue's account: reads, and writes its status and comments (write on the repository; it may not merge, so nor cancel a merge asked for)
	// T opens, closes and reopens the trials' check pull requests, from its own fork, into which G
	// pushes them: an account that only reads the repository (D7), so a trial's own workflows
	// that a pull request starts wait for a person's approval, as any fork's do. nil: F.
	T       Forge
	G       Git
	File    string
	Now     func() time.Time
	Log     *log.Logger
	mu      sync.Mutex
	vmu     sync.Mutex // the view's: Snapshot never waits for a look
	view    []byte
	viewErr string
	s       State
	errAt   string
}

// trialsForge is the forge as the account whose own the check pull requests are.
func (q *Queue) trialsForge() Forge {
	if q.T != nil {
		return q.T
	}
	return q.F
}

// Load reads the kept state, if any.
func (q *Queue) Load() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.keepView()
	if err := q.C.sound(); err != nil {
		return err
	}
	q.s = State{Repo: q.C.Repo, Branch: q.C.Branch}
	b, err := os.ReadFile(q.File)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &q.s)
}

func (q *Queue) save() error {
	b, err := json.MarshalIndent(q.s, "", " ")
	if err != nil {
		return err
	}
	tmp := q.File + ".tmp"
	if err := os.MkdirAll(filepath.Dir(q.File), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, q.File)
}

// Snapshot is the state, for the page.
// It is the queue as the last look left it: a look under way (which may take minutes) doesn't
// hold the page up.
func (q *Queue) Snapshot() (State, string) {
	q.vmu.Lock()
	defer q.vmu.Unlock()
	var s State
	json.Unmarshal(q.view, &s)
	return s, q.viewErr
}

// keepView keeps what Snapshot shows. The caller holds q.mu.
func (q *Queue) keepView() {
	b, _ := json.Marshal(q.s)
	q.vmu.Lock()
	q.view, q.viewErr = b, q.errAt
	q.vmu.Unlock()
}

func (q *Queue) now() time.Time {
	if q.Now != nil {
		return q.Now()
	}
	return time.Now()
}

func (q *Queue) logf(f string, a ...any) {
	if q.Log != nil {
		q.Log.Printf(q.C.Repo+": "+f, a...)
	}
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func (q *Queue) branchOf(n int64) string { return fmt.Sprintf("mq/%s/%d", q.C.Branch, n) }

// Tick moves the queue on by what the forge says now, and keeps what it came to.
func (q *Queue) Tick(ctx context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	// What is to be told is told also by a look that failed.
	err := errors.Join(q.tick(ctx), q.tell(ctx))
	if err != nil {
		q.errAt = q.now().UTC().Format(time.RFC3339) + ": " + err.Error()
		q.logf("%v", err)
	} else {
		q.errAt = ""
	}
	if serr := q.save(); serr != nil && err == nil {
		err = serr
	}
	q.keepView()
	return err
}

func (q *Queue) tick(ctx context.Context) error {
	c := q.C
	open, err := q.F.OpenPulls(ctx, c.Repo, c.Branch)
	if err != nil {
		return fmt.Errorf("the pull requests can't be read: %w", err)
	}
	byNum := map[int64]forge.Pull{}
	for _, p := range open {
		byNum[p.Number] = p
	}
	if err := q.G.Fetch(ctx, c.Branch); err != nil {
		return err
	}

	// Those in the queue, as they are now. One that can't be read is left as it is for this look,
	// and said; the others go on (REQ-7). One the forge no longer has (404) leaves.
	var errs []error
	unread := map[int64]bool{} // not let go in this look: what stops it may be what wasn't read, or it is on its way out
	for i := 0; i < len(q.s.Entries); i++ {
		e := q.s.Entries[i]
		p, ok := byNum[e.Number]
		if !ok {
			if p, err = q.F.Pull(ctx, c.Repo, e.Number); err != nil {
				if forge.Code(err) == http.StatusNotFound {
					q.leave(ctx, i, Gone{Result: "left", Why: "it is gone from the forge"})
					i--
					continue
				}
				errs = append(errs, fmt.Errorf("#%d can't be read: %w", e.Number, err))
				unread[e.Number] = true
				continue
			}
		}
		why, err := q.stands(ctx, e, p)
		stop := ""
		if err == nil && why == "" && !p.Merged && !e.Released.IsZero() {
			stop, err = q.stopped(ctx, e)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("#%d can't be read: %w", e.Number, err))
			unread[e.Number] = true
			continue
		}
		switch {
		case p.Merged:
			q.merged(ctx, i, p)
			i--
		case stop != "":
			if q.fail(ctx, i, "left", stop, "It passed and was let go, but the forge hadn't merged it yet.") {
				i--
			}
		case why != "":
			// Its status says where it is in the queue, and it is in it no more. One that may
			// carry success has that taken back first, or stays.
			if !e.Green && e.Said != "" {
				q.s.Untold = append(q.s.Untold, Notice{Title: fmt.Sprintf("that #%d left the queue", e.Number), Number: e.Number, Head: e.Head,
					Status: &forge.Status{Context: c.Context, State: "pending", Description: "left the merge queue: " + why, TargetURL: c.Page}})
			}
			if q.takeBack(ctx, i, why) {
				if p.State == "open" && p.Head != e.Head { // the forge's page shows the newest commit, with the old request and maybe the old approval
					q.s.Untold = append(q.s.Untold, Notice{Title: fmt.Sprintf("what #%d needs", e.Number), Number: e.Number, Head: p.Head,
						Status: &forge.Status{Context: c.Context, State: "pending", Description: "not in the queue, since its branch moved: approve this commit, cancel the auto merge and ask for it again", TargetURL: c.Page}})
				}
				q.leave(ctx, i, Gone{Result: "left", Why: why})
				i--
			} else {
				unread[e.Number] = true
			}
		}
	}

	// The branch moved by something other than the queue: everything is checked again on it.
	// Read after those in the queue, so that a merge of the queue's is seen as that first.
	main, err := q.F.Head(ctx, c.Repo, c.Branch)
	if err != nil {
		return fmt.Errorf("the branch can't be read: %w", err)
	}
	if main != q.s.Main {
		if here, err := q.G.Has(ctx, main); err != nil {
			return err
		} else if !here {
			if err := q.G.Fetch(ctx, c.Branch); err != nil {
				return err
			}
		}
		tree, err := q.G.Tree(ctx, main)
		if err != nil {
			return err
		}
		switch {
		case len(q.s.Entries) > 0 && !q.s.Entries[0].Released.IsZero() && tree == q.s.Entries[0].Tree:
			// The first, let go, has just merged, and its pull request isn't read so yet: the
			// next look sees it merged.
			tree = q.s.MainTree
			main = q.s.Main
		case tree != q.s.MainTree:
			if q.s.Main != "" {
				q.outside(main)
			}
			q.resetFrom(0)
		}
		q.s.Main, q.s.MainTree = main, tree
	}

	// Who joins: asked to merge when checks succeed since its newest push, approved, not a draft, in the order asked.
	type cand struct {
		p  forge.Pull
		by string
		at time.Time
	}
	var join []cand
	for _, p := range open {
		if p.Draft || slices.ContainsFunc(q.s.Entries, func(e Entry) bool { return e.Number == p.Number }) {
			continue
		}
		on, by, at, err := q.F.Scheduled(ctx, c.Repo, p.Number)
		if err != nil {
			errs = append(errs, fmt.Errorf("#%d can't be read: %w", p.Number, err))
			continue // it joins at a later look
		}
		if !on {
			continue
		}
		if f, ok := q.s.Failed[fmt.Sprintf("%d@%s", p.Number, p.Head)]; ok && !at.After(f) {
			continue // failed as it is: it joins again when asked again
		}
		rs, err := q.F.Reviews(ctx, c.Repo, p.Number)
		if err != nil {
			errs = append(errs, fmt.Errorf("#%d can't be read: %w", p.Number, err))
			continue
		}
		approved, against := c.weigh(rs, p.Head)
		if len(against) > 0 {
			q.sayAgainst(ctx, p, at, against)
			continue
		}
		if !approved {
			q.sayUnapproved(ctx, p, at, rs)
			continue
		}
		join = append(join, cand{p, by, at})
	}
	slices.SortStableFunc(join, func(a, b cand) int { return a.at.Compare(b.at) })
	for _, j := range join {
		q.s.Entries = append(q.s.Entries, Entry{Number: j.p.Number, Title: j.p.Title, URL: j.p.URL, Head: j.p.Head, By: j.by, Joined: q.now()})
		q.logf("#%d joined, asked by %s", j.p.Number, j.by)
	}

	// Each step goes on whatever the one before met: a trial that can't be made now doesn't keep
	// a passed front from its merge, nor a check from being read (REQ-7).
	terr := q.trials(ctx)
	cerr := q.checks(ctx)
	q.release(ctx, unread)
	q.tellPlaces(ctx)
	q.watchRule(ctx)
	return errors.Join(append(errs, terr, cerr)...)
}

// watchRule reads the branch's protection, as far as the queue's account may (a writer sees
// whether it is protected, which checks it requires and how many approvals; not whom it
// applies to, nor who may push: the homelab's reconcile, with the owner's rights, keeps those).
// Each change of it is said to Bruce, also one back to a rule he was told of before; so is a rule
// that doesn't require the queue's status, which lets merges past the queue (REQ-10).
func (q *Queue) watchRule(ctx context.Context) {
	r, err := q.F.Rule(ctx, q.C.Repo, q.C.Branch)
	if err != nil {
		q.logf("the protection of %s can't be read: %v", q.C.Branch, err)
		return
	}
	now := r.String()
	was := q.s.Rule
	q.s.Rule = now
	if was == now {
		return
	}
	weak := ""
	if !r.Protected || !r.StatusCheck || !slices.Contains(r.Contexts, q.C.Context) {
		weak = fmt.Sprintf(" It doesn't require the queue's status (%s): a merge can go past the queue.", q.C.Context)
	}
	if was == "" && weak == "" {
		return // the first look, and as it should be
	}
	what := fmt.Sprintf("The protection of %s of %s is now: %s.", q.C.Branch, q.C.Repo, now)
	if was != "" {
		what = fmt.Sprintf("The protection of %s of %s changed, from: %s; to: %s.", q.C.Branch, q.C.Repo, was, now)
	}
	q.notice(fmt.Sprintf("merge-queue: the protection of %s changed", q.C.Branch),
		what+weak+" If that wasn't meant, see who changed it (the repository's settings) and put it back.")
}

// notice has Tell told of something. It is kept with the state that what it tells of was read from,
// so that neither a call the forge doesn't take nor a restart loses it.
func (q *Queue) notice(title, body string) {
	if q.C.Tell != "" {
		body = "@" + q.C.Tell + " " + body
	}
	q.logf("%s", body)
	q.s.Untold = append(q.s.Untold, Notice{Title: title, Body: body})
}

// tell says each notice, and keeps those that the forge doesn't take for the next look. One whose
// reply was lost is said again: better than never. Those of one pull request are said in their
// order, so a later one waits for the one before. One whose pull request, or commit, is gone (404) is let go.
func (q *Queue) tell(ctx context.Context) error {
	var errs []error
	var left []Notice
	waits := map[int64]bool{}
	for _, n := range q.s.Untold {
		if waits[n.Number] {
			left = append(left, n)
			continue
		}
		err := q.say(ctx, &n)
		switch {
		case err == nil:
		case n.Number != 0 && forge.Code(err) == http.StatusNotFound:
			q.logf("%s can't be said, it is gone from the forge: %v", n.Title, err)
		default:
			errs = append(errs, fmt.Errorf("can't tell yet of %q: %w", n.Title, err))
			left = append(left, n)
			waits[n.Number] = n.Number != 0
		}
	}
	q.s.Untold = left
	return errors.Join(errs...)
}

// say says one notice, or what is left of it. The comment goes before the status: whoever is told by
// the status finds the comment that says why.
func (q *Queue) say(ctx context.Context, n *Notice) error {
	if n.Number == 0 {
		return q.F.OpenIssue(ctx, q.C.Repo, n.Title, n.Body)
	}
	if n.Body != "" {
		if err := q.F.Comment(ctx, q.C.Repo, n.Number, n.Body); err != nil {
			return err
		}
		n.Body = ""
	}
	// A status is the commit's, whichever pull request it is said for. While one with this commit is in the
	// queue, itself again or another, the status is that one's place there, or what lets it merge.
	if n.Status == nil || slices.ContainsFunc(q.s.Entries, func(e Entry) bool { return e.Head == n.Head }) {
		return nil
	}
	return q.F.SetStatus(ctx, q.C.Repo, n.Head, *n.Status)
}

// stands: why the entry no longer stands as it joined, or "".
func (q *Queue) stands(ctx context.Context, e Entry, p forge.Pull) (string, error) {
	switch {
	case p.Merged:
		return "", nil
	case p.State != "open":
		return "it was closed", nil
	case p.Head != e.Head:
		return fmt.Sprintf("its branch moved to %s; it joins again, at the end, when that is approved and its merge asked for", short(p.Head)), nil
	case p.Base != q.C.Branch:
		return "it merges into another branch now", nil
	case p.Draft:
		return "it is a draft now", nil
	}
	if !e.Released.IsZero() {
		return "", nil // the forge has it: its schedule is used up as it merges (stopped looks on)
	}
	on, _, _, err := q.F.Scheduled(ctx, q.C.Repo, e.Number)
	if err != nil {
		return "", err
	}
	if !on {
		return "its merge is no longer asked for as it is (cancelled, or asked for before its newest push)", nil
	}
	rs, err := q.F.Reviews(ctx, q.C.Repo, e.Number)
	if err != nil {
		return "", err
	}
	approved, against := q.C.weigh(rs, e.Head)
	if len(against) > 0 {
		return holds(against), nil // said on it as it doesn't join again, in this look
	}
	if !approved {
		return "its approval is no longer there", nil
	}
	return "", nil
}

// stopped: what stops one that was let go and that the forge hasn't merged yet, or "": a request for changes, that its
// approval is taken back, with which the forge won't merge it any more, or one it needed of one person, which the forge
// doesn't look at.
func (q *Queue) stopped(ctx context.Context, e Entry) (string, error) {
	rs, err := q.F.Reviews(ctx, q.C.Repo, e.Number)
	if err != nil {
		return "", err
	}
	why := ""
	if approved, against := q.C.weigh(rs, e.Head); len(against) > 0 {
		why = holds(against)
	} else if !approved {
		why = "its approval is no longer there"
	}
	for _, by := range e.LetBy {
		if approves(rs, by, e.Head) || why != "" {
			continue
		}
		// It was let go on an earlier yes (stillYes), which is still that: nothing else of it has changed since.
		if yes, _, err := q.F.Yes(ctx, q.C.Repo, e.Number, by, rs); err != nil {
			return "", err
		} else if yes == "" || yes == e.Head {
			why = "it changes what only " + by + " lets in, and their approval is no longer there"
		}
	}
	if why == "" {
		return "", nil
	}
	if p, err := q.F.Pull(ctx, q.C.Repo, e.Number); err != nil || p.Merged {
		return "", err // it merged meanwhile: the next look says so
	}
	return why, nil
}

// resetFrom forgets the trials of those from i on: they are made again.
func (q *Queue) resetFrom(i int) {
	for j := i; j < len(q.s.Entries); j++ {
		e := &q.s.Entries[j]
		e.Trial, e.Tree, e.OnTree, e.Passed, e.Retried, e.Pushed = "", "", "", false, false, time.Time{}
		e.Held = ""
		e.Released = time.Time{}
	}
}

// held: entry i failed or conflicts, and whether that is its own fault can't be told yet, since one
// ahead of it, that it was checked on, hasn't passed. It keeps its place, with why. If one ahead
// leaves, it is tried again without that one (leave); if they pass, what is found wrong counts.
// Whatever takes one out for what its trial came to asks this first (REQ-4); a check that never
// reports needn't: the one ahead's was started before it, so has passed or run out before it.
func (q *Queue) held(i int, why string) bool {
	if !slices.ContainsFunc(q.s.Entries[:i], func(a Entry) bool { return !a.Passed }) {
		return false
	}
	if e := &q.s.Entries[i]; e.Held != why {
		e.Held = why
		q.logf("#%d: %s: kept until those ahead of it have their results", e.Number, why)
	}
	return true
}

// HeldWords is why a held one is still in the queue, for the page and its status.
func (e Entry) HeldWords() string {
	return e.Held + ", but one ahead hasn't passed yet: it counts only if those ahead pass"
}

// leave takes entry i out, ends its check, and has those behind it checked again without it.
func (q *Queue) leave(ctx context.Context, i int, g Gone) {
	e := q.s.Entries[i]
	g.Number, g.Title, g.Head, g.At = e.Number, e.Title, e.Head, q.now()
	q.s.Entries = slices.Delete(q.s.Entries, i, i+1)
	if g.Result != "merged" {
		q.resetFrom(i)
	}
	q.endCheck(ctx, e)
	q.s.Gone = append(q.s.Gone, g)
	if len(q.s.Gone) > goneKept {
		q.s.Gone = slices.Clone(q.s.Gone[len(q.s.Gone)-goneKept:])
	}
	q.logf("#%d left the queue: %s: %s", e.Number, g.Result, g.Why)
}

func (q *Queue) endCheck(ctx context.Context, e Entry) {
	if e.Check != 0 {
		if err := q.trialsForge().ClosePull(ctx, q.C.Repo, e.Check); err != nil {
			q.logf("#%d's check #%d can't be closed: %v", e.Number, e.Check, err)
		}
	}
	if err := q.G.Delete(ctx, q.branchOf(e.Number)); err != nil {
		q.logf("#%d's trial branch can't be deleted: %v", e.Number, err)
	}
}

// takeBack ends the status with which the forge could merge entry i, before it leaves for why. Every
// way out asks it, but for one that is merged, or gone from the forge. False: the forge didn't take
// the call, and the entry stays, for the next look to try again.
func (q *Queue) takeBack(ctx context.Context, i int, why string) bool {
	e := &q.s.Entries[i]
	if !e.Green {
		return true
	}
	err := q.F.SetStatus(ctx, q.C.Repo, e.Head, forge.Status{Context: q.C.Context, State: "pending", Description: "left the merge queue: " + why, TargetURL: q.C.Page})
	if err != nil && forge.Code(err) != http.StatusNotFound { // not found: the commit is no more
		q.logf("#%d stays (%s): the status that lets it merge can't be taken back: %v", e.Number, why, err)
		return false
	}
	e.Green = false
	return true
}

// fail takes one out that failed its check or doesn't merge, and has it said on it (tell). It answers whether
// it is out: not while the status that lets it merge can't be taken back.
func (q *Queue) fail(ctx context.Context, i int, result, short, long string) bool {
	if !q.takeBack(ctx, i, short) {
		return false
	}
	e := q.s.Entries[i]
	text := fmt.Sprintf("**Left the merge queue: %s.**\n\n%s\n\nIt joins again, at the end, when its merge is asked for again: after a mend, once the new commit is approved. "+
		"The forge still shows the old request, which no longer counts: cancel it there, then ask again (\"Merge when checks succeed\"). AAE's merge_pull_request does both.", short, long)
	q.s.Untold = append(q.s.Untold, Notice{Title: fmt.Sprintf("why #%d left the queue", e.Number), Body: text, Number: e.Number, Head: e.Head,
		Status: &forge.Status{Context: q.C.Context, State: "failure", Description: short, TargetURL: q.checkURL(e)}})
	if q.s.Failed == nil {
		q.s.Failed = map[string]time.Time{}
	}
	q.s.Failed[fmt.Sprintf("%d@%s", e.Number, e.Head)] = q.now()
	q.leave(ctx, i, Gone{Result: result, Why: short})
	return true
}

func (q *Queue) checkURL(e Entry) string {
	if e.Check == 0 {
		return q.C.Page
	}
	if p, err := q.F.Pull(context.Background(), q.C.Repo, e.Check); err == nil && p.URL != "" {
		return p.URL
	}
	return q.C.Page
}

// merged: the forge merged entry i.
func (q *Queue) merged(ctx context.Context, i int, p forge.Pull) {
	e := q.s.Entries[i]
	if e.Released.IsZero() {
		// Merged, but not let go by the queue: an override, or somebody past the rule. The
		// branch moved by it is seen as moved from outside (checked again, and said).
		q.leave(ctx, i, Gone{Result: "override", Why: "merged without the queue's pass", Merge: p.MergeCommit})
		return
	}
	tree := ""
	if p.MergeCommit != "" {
		if err := q.G.Fetch(ctx, q.C.Branch); err == nil {
			tree, _ = q.G.Tree(ctx, p.MergeCommit)
		}
	}
	q.leave(ctx, i, Gone{Result: "merged", Why: "passed as it merged", Merge: p.MergeCommit})
	if tree != "" && tree == e.Tree {
		// What merged is what was checked: those behind stand as they were made.
		q.s.Main, q.s.MainTree = p.MergeCommit, tree
	} else {
		q.logf("#%d merged as %s, whose tree %s is not the checked %s: those behind are checked again", e.Number, short(p.MergeCommit), short(tree), short(e.Tree))
		q.resetFrom(0)
	}
	q.s.Untold = append(q.s.Untold, Notice{Title: fmt.Sprintf("that #%d merged", e.Number), Number: e.Number, Body: fmt.Sprintf("Merged by the merge queue as %s, after it passed as it merges: %s at %s with those ahead of it (%s), checked in #%d.",
		p.MergeCommit, q.C.Branch, short(e.Trial), map[bool]string{true: "the merged tree is the checked tree", false: "the merged tree differs from the checked one, so those behind it are checked again"}[tree == e.Tree], e.Check)})
}

// outside: the branch moved to a commit the queue didn't let in. Said to Bruce, each time.
func (q *Queue) outside(main string) {
	q.notice(fmt.Sprintf("merge-queue: %s moved outside the queue, to %s", q.C.Branch, short(main)),
		fmt.Sprintf("%s of %s is at %s, which the merge queue didn't let in: an override, or a push or merge past the branch's protection. "+
			"The queue's checks start again on it. If that wasn't meant, see who did it (the branch's history, and its protection).", q.C.Branch, q.C.Repo, main))
}

// trials makes the trial of each of the first AtOnce that has none: the trial of the one
// ahead (or the branch), with it merged in, pushed to its branch of the fork, and its check opened.
// None is made behind one that is held: that one leaves or is made again, and so would this be.
func (q *Queue) trials(ctx context.Context) error {
	c := q.C
	for i := 0; i < len(q.s.Entries) && i < max(c.AtOnce, 1); i++ {
		e := &q.s.Entries[i]
		if i > 0 && q.s.Entries[i-1].Held != "" {
			return nil
		}
		if e.Trial != "" {
			continue
		}
		on, onTree := q.s.Main, q.s.MainTree
		if i > 0 {
			on, onTree = q.s.Entries[i-1].Trial, q.s.Entries[i-1].Tree
		}
		if on == "" {
			return nil
		}
		if err := q.G.Fetch(ctx, c.Branch, e.Number); err != nil {
			return err
		}
		if here, err := q.G.Has(ctx, on); err != nil {
			return err
		} else if !here {
			q.resetFrom(0) // lost from the cache: all are made again
			return nil
		}
		if h, err := q.G.Rev(ctx, gitx.PullHead(e.Number)); err != nil || h != e.Head {
			if out, err := q.untaken(ctx, i, h); err != nil {
				return err
			} else if out {
				i--
			}
			continue
		}
		e.Untaken = time.Time{}
		var ahead []string
		for _, x := range q.s.Entries[:i] {
			ahead = append(ahead, fmt.Sprintf("#%d", x.Number))
		}
		what := c.Branch
		if len(ahead) > 0 {
			what += " + " + strings.Join(ahead, " + ")
		}
		sha, tree, conflict, err := q.G.Merge(ctx, on, e.Head, fmt.Sprintf("merge-queue: #%d onto %s\n\n%s at %s, then #%d at %s.", e.Number, what, what, short(on), e.Number, short(e.Head)))
		if err != nil {
			return err
		}
		if conflict && q.held(i, "conflicts with "+what) {
			continue
		}
		if conflict {
			long := fmt.Sprintf("It doesn't merge cleanly onto %s.", what)
			if i > 0 {
				long += " It may merge onto the branch as it is: bring it up to date once those ahead of it are in."
			} else {
				long += " Bring the branch up to date (merge " + c.Branch + " into it, mend the conflict) and push."
			}
			if !q.fail(ctx, i, "conflict", "conflicts with "+what, long) {
				return nil // none is made behind one on its way out
			}
			i--
			continue
		}
		if err := q.G.Push(ctx, sha, q.branchOf(e.Number)); err != nil {
			return err
		}
		if e.Check == 0 {
			n, err := q.trialsForge().OpenPull(ctx, c.Repo, c.ForkOwner+":"+q.branchOf(e.Number), c.Branch,
				fmt.Sprintf("merge-queue check of #%d (automatic: ignore it, it closes by itself)", e.Number),
				fmt.Sprintf("**Nothing to do here: don't approve, merge or close this.** It closes by itself.\n\nThe merge queue's check of #%d as it will merge: %s, then #%d. This pull request is only where the check runs; it is never merged, and is closed when #%d leaves the queue.", e.Number, what, e.Number, e.Number))
			if err != nil {
				return err
			}
			e.Check = n
		}
		e.Trial, e.Tree, e.OnTree, e.Pushed, e.Passed, e.Retried = sha, tree, onTree, q.now(), false, false
		e.Held = ""
		q.logf("#%d's trial %s on %s pushed; checked in #%d", e.Number, short(sha), what, e.Check)
	}
	return nil
}

// untaken: the forge's own copy of entry i (refs/pull/N/head), which its trial is made from, is at the commit had ("": there is none),
// not at its head. Its head has just moved, and the next look takes it out; or the forge is still taking the push in; or
// it never will, since it was pushed to while it was closed, or the forge failed at it: then it leaves, once its time is up, since
// nothing behind it can be tried while it stays. It answers whether it is out.
func (q *Queue) untaken(ctx context.Context, i int, had string) (bool, error) {
	e := &q.s.Entries[i]
	if e.Untaken.IsZero() {
		e.Untaken = q.now()
	}
	if q.now().Sub(e.Untaken) < takenWait {
		return false, nil
	}
	s, err := q.F.Shown(ctx, q.C.Repo, e.Number, e.Head, nil) // only for whether a push mends it
	if err != nil {
		return false, err
	}
	at := "is still at " + short(had)
	if had == "" {
		at = "isn't there"
	}
	return q.fail(ctx, i, "failed", "the forge hasn't taken in its newest commit",
		fmt.Sprintf("Its newest commit is %s, but the forge's own copy of it (refs/pull/%d/head), which is what is checked and shown, %s. A push while it is closed does that. %s", short(e.Head), e.Number, at, q.anew(s.Gap))), nil
}

// limit is how long a check may give no result.
func (c Config) limit(check string) time.Duration {
	for _, i := range c.ChecksIf {
		if d, err := time.ParseDuration(i.Timeout); i.Check == check && err == nil {
			return d
		}
	}
	return c.Timeout
}

// needs is the statuses entry e's trial must pass: Checks, and those of ChecksIf whose paths its
// own pull request changes, as it merges onto what is ahead of it. Asked at each look, so that a
// change of the configuration counts for the trials that are there already.
func (q *Queue) needs(ctx context.Context, e *Entry) ([]string, error) {
	want := slices.Clone(q.C.Checks)
	for _, c := range q.C.ChecksIf {
		changes, err := q.G.Changes(ctx, e.Trial, c.Paths)
		if err != nil {
			return nil, fmt.Errorf("#%d: whether it needs %s can't be told: %w", e.Number, c.Check, err)
		}
		if changes {
			want = append(want, c.Check)
		}
	}
	return want, nil
}

// checks reads each trial's check.
func (q *Queue) checks(ctx context.Context) error {
	c := q.C
	for i := 0; i < len(q.s.Entries); i++ {
		e := &q.s.Entries[i]
		if e.Trial == "" || e.Passed {
			continue
		}
		if len(c.ChecksIf) > 0 {
			if here, err := q.G.Has(ctx, e.Trial); err != nil {
				return err
			} else if !here {
				q.resetFrom(i) // lost from the cache: made again at the next look
				return nil
			}
		}
		wants, err := q.needs(ctx, e)
		if err != nil {
			return err
		}
		st, err := q.F.Statuses(ctx, c.Repo, e.Trial)
		if err != nil {
			return err
		}
		passed, failed, silent := true, "", []string{} // silent: no result, and its time is up
		mute := func(check, how string) {
			passed = false
			if d := c.limit(check); q.now().Sub(e.Pushed) > d {
				silent = append(silent, fmt.Sprintf("%s%s in %s", check, how, d))
			}
		}
		for _, want := range wants {
			s, ok := st[want]
			switch {
			case !ok:
				mute(want, " (never seen)")
			case s.State == "pending":
				mute(want, "")
			case s.State != "success":
				passed, failed = false, want+": "+s.Description
			}
		}
		if failed == "" {
			e.Held = "" // it was run again by hand
		}
		switch {
		case failed != "" && q.held(i, "its check failed"):
		case failed != "":
			long := fmt.Sprintf("Its check (#%d), of it merged onto %s with those ahead of it, failed: %s.", e.Check, c.Branch, failed)
			if excerpt, err := q.F.FailureLog(ctx, c.Repo, e.Trial); err != nil {
				q.logf("#%d: its check's log can't be read: %v", e.Number, err)
				long += "\n\nIts log couldn't be read:\n\n" + fenced(err.Error())
			} else {
				long += "\n\nWhat the log says:\n\n" + fenced(excerpt)
			}
			if q.fail(ctx, i, "failed", "its check failed as it merges", long) {
				i--
			}
		case passed:
			e.Passed = true
			q.logf("#%d passed (trial %s)", e.Number, short(e.Trial))
		case len(silent) > 0 && !e.Retried:
			// No result in time: its check is started again once (closed and opened again).
			q.logf("#%d's check gave no result (%s): started again", e.Number, strings.Join(silent, ", "))
			q.trialsForge().ClosePull(ctx, c.Repo, e.Check)
			if err := q.trialsForge().ReopenPull(ctx, c.Repo, e.Check); err != nil {
				q.logf("#%d: its check #%d can't be opened again: %v", e.Number, e.Check, err)
			}
			e.Retried, e.Pushed = true, q.now()
		case len(silent) > 0:
			if q.fail(ctx, i, "failed", "its check gave no result in time, twice",
				fmt.Sprintf("Its check (#%d) gave no result in time, and none again when it was started once more: %s. Nothing is wrong with it that is known: ask for its merge again.", e.Check, strings.Join(silent, ", "))) {
				i--
			}
		}
	}
	return nil
}

// fenced is text as a code block whatever it holds: its fence is longer than any in it.
func fenced(text string) string {
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	return fence + "\n" + text + "\n" + fence
}

// release lets the forge merge the first, once it passed on the branch as it is.
func (q *Queue) release(ctx context.Context, unread map[int64]bool) {
	if len(q.s.Entries) == 0 {
		return
	}
	e := &q.s.Entries[0]
	switch {
	case unread[e.Number] && e.Released.IsZero():
		// Its approval and reviews weren't read in this look: let go only once they are.
	case !e.Released.IsZero():
		if q.now().Sub(e.Released) > q.C.release() {
			why, long := q.unmerged(ctx, *e)
			q.fail(ctx, 0, "failed", why, long)
		}
	case e.Passed && e.OnTree == q.s.MainTree:
		if ok, err := q.letGo(ctx, e); err != nil {
			q.logf("#%d stays: whether it may go in can't be told: %v", e.Number, err)
			return
		} else if !ok {
			return
		}
		desc := fmt.Sprintf("passed as it merges onto %s %s (tree %s)", q.C.Branch, short(q.s.Main), short(e.Tree))
		e.Green = true // also if the call fails: its reply may be what was lost
		if err := q.F.SetStatus(ctx, q.C.Repo, e.Head, forge.Status{Context: q.C.Context, State: "success", Description: desc, TargetURL: q.checkURL(*e)}); err != nil {
			q.logf("#%d: its status can't be set: %v", e.Number, err)
			return
		}
		e.Released, e.Said = q.now(), desc
		q.logf("#%d released: %s", e.Number, desc)
	}
}

// letGo: the first, passed, may be merged for what only its merge shows: its trial is that merge. One that may not leaves.
func (q *Queue) letGo(ctx context.Context, e *Entry) (bool, error) {
	if here, err := q.G.Has(ctx, e.Trial); err != nil {
		return false, err
	} else if !here {
		q.resetFrom(0) // lost from the cache: made again at the next look
		return false, nil
	}
	if ok, err := q.asShown(ctx, e); err != nil || !ok {
		return false, err
	}
	return q.guarded(ctx, e)
}

// tellPlaces sets each one's status to where it is, when that changes.
func (q *Queue) tellPlaces(ctx context.Context) {
	for i := range q.s.Entries {
		e := &q.s.Entries[i]
		if !e.Released.IsZero() {
			continue
		}
		say := fmt.Sprintf("in the merge queue, %d ahead: waiting", i)
		switch {
		case e.Passed:
			say = fmt.Sprintf("in the merge queue, %d ahead: passed, merges when those ahead are in", i)
		case e.Held != "":
			say = fmt.Sprintf("in the merge queue, %d ahead: %s", i, e.HeldWords())
		case e.Trial != "":
			say = fmt.Sprintf("in the merge queue, %d ahead: being checked as it merges", i)
		}
		if say == e.Said {
			continue
		}
		if err := q.F.SetStatus(ctx, q.C.Repo, e.Head, forge.Status{Context: q.C.Context, State: "pending", Description: say, TargetURL: q.C.Page}); err != nil {
			q.logf("#%d: its status can't be set: %v", e.Number, err)
			continue
		}
		e.Said, e.Green = say, false
	}
}
