// Package forge is the queue's Forgejo: the few calls of its REST API that the queue makes,
// as the queue's own account.
package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Pull is a pull request as the queue needs it.
type Pull struct {
	Number      int64
	Title       string
	URL         string
	Head        string // its newest commit
	Base        string // the branch it merges into
	Draft       bool
	State       string // open, closed
	Merged      bool
	MergeCommit string
	User        string
}

// Status is one context's newest commit status.
type Status struct {
	Context     string
	State       string // pending, success, error, failure, warning
	Description string
	TargetURL   string
}

// Forgejo talks to one forge with one token.
type Forgejo struct {
	URL   string // https://git.example.org
	Token string
	// Logs is where a run's jobs and a job's log are asked (design.md D9): the two calls
	// Forgejo 16 has and 15 hasn't. Empty: URL. It is given the token too.
	Logs string
	HC   *http.Client
}

func (f *Forgejo) call(ctx context.Context, method, path string, in, out any) error {
	return f.callAt(ctx, f.URL, method, path, in, out)
}

// callAt is call, asked of the API at base.
func (f *Forgejo) callAt(ctx context.Context, base, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+"/api/v1"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "token "+f.Token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := f.HC
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode/100 != 2 {
		return &Error{Method: method, Path: path, Code: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	if s, ok := out.(*string); ok {
		*s = string(data)
		return nil
	}
	return json.Unmarshal(data, out)
}

// Error is the forge's refusal.
type Error struct {
	Method, Path string
	Code         int
	Body         string
}

func (e *Error) Error() string {
	b := e.Body
	if len(b) > 300 {
		b = b[:300]
	}
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Code, b)
}

// Code is the HTTP status of a forge refusal, or 0.
func Code(err error) int {
	if e, ok := err.(*Error); ok {
		return e.Code
	}
	return 0
}

func esc(repo string) string {
	o, n, _ := strings.Cut(repo, "/")
	return url.PathEscape(o) + "/" + url.PathEscape(n)
}

// Head is a branch's newest commit.
func (f *Forgejo) Head(ctx context.Context, repo, branch string) (string, error) {
	var b struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := f.call(ctx, "GET", "/repos/"+esc(repo)+"/branches/"+url.PathEscape(branch), nil, &b); err != nil {
		return "", err
	}
	return b.Commit.ID, nil
}

type apiPull struct {
	Number         int64  `json:"number"`
	Title          string `json:"title"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Draft          bool   `json:"draft"`
	Merged         bool   `json:"merged"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	User           struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		SHA  string `json:"sha"`
		Ref  string `json:"ref"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (a apiPull) pull() Pull {
	return Pull{Number: a.Number, Title: a.Title, URL: a.HTMLURL, Head: a.Head.SHA, Base: a.Base.Ref,
		Draft: a.Draft || isWIP(a.Title), State: a.State, Merged: a.Merged, MergeCommit: a.MergeCommitSHA, User: a.User.Login}
}

// isWIP: Forgejo's own work-in-progress prefixes, which it won't merge.
func isWIP(title string) bool {
	t := strings.ToUpper(strings.TrimSpace(title))
	for _, p := range []string{"WIP:", "[WIP]", "DRAFT:", "[DRAFT]"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// OpenPulls lists the open pull requests into a branch.
func (f *Forgejo) OpenPulls(ctx context.Context, repo, base string) ([]Pull, error) {
	var out []Pull
	for page := 1; page <= 20; page++ {
		var ps []apiPull
		if err := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/pulls?state=open&limit=50&page=%d", esc(repo), page), nil, &ps); err != nil {
			return nil, err
		}
		for _, a := range ps {
			if a.Base.Ref == base {
				out = append(out, a.pull())
			}
		}
		if len(ps) < 50 {
			break
		}
	}
	return out, nil
}

// Pull reads one pull request.
func (f *Forgejo) Pull(ctx context.Context, repo string, n int64) (Pull, error) {
	var a apiPull
	if err := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d", esc(repo), n), nil, &a); err != nil {
		return Pull{}, err
	}
	return a.pull(), nil
}

// Scheduled says whether the merge of a pull request as it is now is asked for ("Merge when
// checks succeed"), by whom and since when. The forge shows it only in the timeline: its newest
// pull_scheduled_merge or pull_cancel_scheduled_merge says (a merge ends it too). A request is for
// the commit, and the branch it merges into, that it was made for: a push or a change of that
// branch after it ends it, though the forge itself keeps it (design.md D8). So does closing it: a
// push while it is closed isn't in the timeline.
//
// The whole timeline is read in one call, with no page asked for. By pages its end can't be told:
// the forge takes a page of events and then leaves out those the account may not see and inline
// review comments, so a page in the middle comes back short, or empty.
func (f *Forgejo) Scheduled(ctx context.Context, repo string, n int64) (on bool, by string, at time.Time, err error) {
	var evs []struct {
		Type string `json:"type"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Created time.Time `json:"created_at"`
	}
	if err := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/issues/%d/timeline", esc(repo), n), nil, &evs); err != nil {
		return false, "", time.Time{}, err
	}
	for _, e := range evs {
		switch e.Type {
		case "pull_scheduled_merge":
			on, by, at = true, e.User.Login, e.Created
		case "pull_cancel_scheduled_merge", "merge_pull", "pull_push", "change_target_branch", "close":
			on, by, at = false, "", time.Time{}
		}
	}
	return on, by, at, nil
}

// Shown is what the timeline vouches for of what a pull request showed, with one commit as its newest.
type Shown struct {
	// From is when a push first named the commit (opening is a push too): from then on, whoever was shown the pull request was
	// shown the diff of this commit against the branch it merges into. Zero: the timeline doesn't vouch for that.
	From time.Time
	// Gap: it was closed, or pointed at another branch, at some time. Then no later push has the timeline vouch for it again.
	Gap bool
	// Saw are those who approved the commit while the timeline vouched for its diff, and didn't take that back, by their name in small letters.
	Saw map[string]bool
}

// Shown reads that from the timeline. rs are the pull request's reviews, read before it.
//
// The timeline stops vouching at a closing. A push while it is closed isn't noted: the commit is its newest once it is open again, while the
// forge may show the diff of the one before; and closed and opened once more, the forge may take the commit up, which isn't
// noted either. Pointed at another branch, its diff was another. The approvals stand through all of it. And whoever was shown that
// may send their approval much later, after a push that is noted: so a closing before the last push leaves nothing that can be told.
//
// Of reviews it goes by the timeline's order too, not by their own times: a draft is dated when it was begun, and each review of
// its giver's touches all their dismissed ones.
func (f *Forgejo) Shown(ctx context.Context, repo string, n int64, commit string, rs []Review) (Shown, error) {
	evs, of, sent, err := f.timeline(ctx, repo, n, rs)
	if err != nil {
		return Shown{}, err
	}
	anew := map[string]bool{} // whose review is asked for: their approval from before doesn't count on the forge until that is withdrawn
	s := Shown{Saw: map[string]bool{}}
	newest, vouches := "", true
	for i, e := range evs { // oldest first
		r, known := of[e.Review]
		who := strings.ToLower(r.User)
		switch e.Type {
		case "change_target_branch":
			s.Gap, vouches = true, false
		case "close":
			s.Gap = true
		case "pull_push":
			vouches = vouches && !s.Gap
			commits := e.pushed()
			if newest = ""; len(commits) > 0 {
				newest = commits[len(commits)-1]
			}
			if s.From.IsZero() && slices.Contains(commits, commit) {
				s.From = e.Created
			}
		case "review":
			switch {
			case !known || sent[e.Review] != i: // a comment, or as it was begun
			case r.Approves && r.Commit == commit && !s.From.IsZero() && !s.Gap:
				s.Saw[who], anew[who] = true, false
			case !r.Approves || anew[who]:
				delete(s.Saw, who)
			}
		case "review_request":
			anew[strings.ToLower(e.Of.Login)] = !e.Withdrawn
		case "dismiss_review": // by hand, or by a push; not by its giver's next review
			if known {
				delete(s.Saw, who)
			}
		}
	}
	if !vouches || newest != commit {
		return Shown{Gap: s.Gap}, nil
	}
	return s, nil
}

// Yes is the commit that somebody approved last, and when a push first named that, where they have said nothing against the
// pull request since and didn't take it back; that a push had the forge dismiss it, or that they are asked again, is no word of theirs.
// (A dismissal in another's name is a push's. By hand it takes an administrator.) "": there is none, or the pull request was closed or
// pointed at another branch at some time, and what they were shown isn't known (Shown). rs are its reviews, read before it.
func (f *Forgejo) Yes(ctx context.Context, repo string, n int64, who string, rs []Review) (commit string, from time.Time, err error) {
	evs, of, sent, err := f.timeline(ctx, repo, n, rs)
	if err != nil {
		return "", time.Time{}, err
	}
	last, named := Review{}, map[string]time.Time{}
	for i, e := range evs { // oldest first
		r, known := of[e.Review]
		theirs := known && strings.EqualFold(r.User, who)
		switch {
		case e.Type == "close" || e.Type == "change_target_branch":
			return "", time.Time{}, nil
		case e.Type == "pull_push":
			for _, c := range e.pushed() {
				if _, before := named[c]; !before {
					named[c] = e.Created
				}
			}
		case e.Type == "review" && theirs && sent[r.ID] == i:
			if last = r; named[r.Commit].IsZero() { // what it showed then isn't known: no push had named it
				last = Review{}
			}
		case e.Type == "dismiss_review" && theirs && r.ID == last.ID && (e.User.Login == "" || strings.EqualFold(e.User.Login, who)):
			last = Review{}
		}
	}
	if !last.Approves {
		return "", time.Time{}, nil
	}
	return last.Commit, named[last.Commit], nil
}

// event is one of a pull request's timeline.
type event struct {
	Type    string    `json:"type"`
	Body    string    `json:"body"`
	Review  int64     `json:"review_id"`
	Created time.Time `json:"created_at"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	// Of a review_request: whose is asked for, and that it no longer is.
	Of struct {
		Login string `json:"login"`
	} `json:"assignee"`
	Withdrawn bool `json:"removed_assignee"`
}

// pushed are the commits that a push brought, oldest first. A forced one's note has what was there, then what is: the first
// didn't come by it.
func (e event) pushed() []string {
	var push struct {
		Commits []string `json:"commit_ids"`
		Forced  bool     `json:"is_force_push"`
	}
	if json.Unmarshal([]byte(e.Body), &push) != nil {
		return nil
	}
	if push.Forced && len(push.Commits) > 1 {
		return push.Commits[1:]
	}
	return push.Commits
}

// timeline is all of it, oldest first, with the reviews by their number, and where the timeline has each as it was sent:
// its last entry, as one written as a draft has one from when it was begun, too.
func (f *Forgejo) timeline(ctx context.Context, repo string, n int64, rs []Review) (evs []event, of map[int64]Review, sent map[int64]int, err error) {
	if err := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/issues/%d/timeline", esc(repo), n), nil, &evs); err != nil {
		return nil, nil, nil, err
	}
	of, sent = map[int64]Review{}, map[int64]int{}
	for _, r := range rs {
		of[r.ID] = r
	}
	for i, e := range evs {
		if e.Type == "review" {
			sent[e.Review] = i
		}
	}
	return evs, of, sent, nil
}

// Review is a verdict on a pull request: an approval, or a request for changes.
type Review struct {
	ID       int64
	User     string
	Approves bool // else it asks for changes
	Commit   string
	At       time.Time // when it was given
	Stale    bool      // the branch was pushed to since
	Official bool      // the forge counts it, in the branch's protection
	Gone     bool      // it was dismissed: an approval by a push, any by its giver's next review or by hand
}

// Reviews are a pull request's verdicts, in the order they were begun, dismissed ones too: not a comment, or a
// draft. A push dismisses approvals (where the protection says so),
// never a request for changes: that one is only marked stale, and stays official until its giver
// reviews again or it is dismissed (Forgejo 15, models/issues/review.go).
//
// All are read, to a page with none: the forge takes a page of 50 and then leaves out other
// people's drafts, so a short page isn't the last.
func (f *Forgejo) Reviews(ctx context.Context, repo string, n int64) ([]Review, error) {
	var out []Review
	for page := 1; page <= 50; page++ {
		var rs []struct {
			ID   int64 `json:"id"`
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			State     string    `json:"state"`
			Commit    string    `json:"commit_id"`
			Begun     time.Time `json:"submitted_at"`
			Updated   time.Time `json:"updated_at"`
			Stale     bool      `json:"stale"`
			Official  bool      `json:"official"`
			Dismissed bool      `json:"dismissed"`
		}
		if err := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d/reviews?limit=50&page=%d", esc(repo), n, page), nil, &rs); err != nil {
			return nil, err
		}
		if len(rs) == 0 {
			return out, nil
		}
		for _, r := range rs {
			v := Review{ID: r.ID, User: r.User.Login, Approves: r.State == "APPROVED", Commit: r.Commit, At: r.Begun, Stale: r.Stale, Official: r.Official, Gone: r.Dismissed}
			if !v.Approves {
				if r.State != "REQUEST_CHANGES" {
					continue
				}
				// submitted_at is when the review was begun, for one written as a draft its first line
				// comment: sending it moves updated_at alone (and no push or later comment does). An
				// approval's isn't used: its dismissal moves it too.
				if r.Updated.After(v.At) && !r.Dismissed {
					v.At = r.Updated
				}
			}
			out = append(out, v)
		}
	}
	return nil, fmt.Errorf("#%d has more reviews than can be read", n) // never "none asks for changes" for want of reading
}

// Statuses are a commit's newest status for each context.
func (f *Forgejo) Statuses(ctx context.Context, repo, sha string) (map[string]Status, error) {
	var c struct {
		Statuses []struct {
			Context     string `json:"context"`
			Status      string `json:"status"`
			Description string `json:"description"`
			TargetURL   string `json:"target_url"`
		} `json:"statuses"`
	}
	if err := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/commits/%s/status", esc(repo), url.PathEscape(sha)), nil, &c); err != nil {
		return nil, err
	}
	out := map[string]Status{}
	for _, s := range c.Statuses {
		out[s.Context] = Status{Context: s.Context, State: s.Status, Description: s.Description, TargetURL: s.TargetURL}
	}
	return out, nil
}

// SetStatus sets a commit status.
func (f *Forgejo) SetStatus(ctx context.Context, repo, sha string, s Status) error {
	d := s.Description
	if len(d) > 250 {
		d = d[:250]
	}
	return f.call(ctx, "POST", fmt.Sprintf("/repos/%s/statuses/%s", esc(repo), url.PathEscape(sha)),
		map[string]string{"state": s.State, "context": s.Context, "description": d, "target_url": s.TargetURL}, nil)
}

// OpenPull opens a pull request from head ("owner:branch") into base.
// One already open from that head into that base is the one asked for: the reply to an earlier
// call may have been lost after the forge made it (409), and it is taken as it is.
func (f *Forgejo) OpenPull(ctx context.Context, repo, head, base, title, body string) (int64, error) {
	var a apiPull
	err := f.call(ctx, "POST", "/repos/"+esc(repo)+"/pulls", map[string]string{"head": head, "base": base, "title": title, "body": body}, &a)
	if err == nil {
		return a.Number, nil
	}
	if Code(err) != http.StatusConflict {
		return 0, err
	}
	owner, branch, _ := strings.Cut(head, ":")
	for page := 1; page <= 20; page++ {
		var ps []apiPull
		if lerr := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/pulls?state=open&limit=50&page=%d", esc(repo), page), nil, &ps); lerr != nil {
			return 0, err
		}
		for _, p := range ps {
			if p.Base.Ref == base && p.Head.Ref == branch && p.Head.Repo != nil && strings.HasPrefix(strings.ToLower(p.Head.Repo.FullName), strings.ToLower(owner)+"/") {
				return p.Number, nil
			}
		}
		if len(ps) < 50 {
			break
		}
	}
	return 0, err
}

// Rule is a branch's protection as a writer sees it (GET /branches/{branch}): the rest of it
// (whom it applies to, who may push) is for the repository's administrators to read.
type Rule struct {
	Protected   bool     `json:"protected"`
	StatusCheck bool     `json:"enable_status_check"`
	Contexts    []string `json:"status_check_contexts"`
	Approvals   int      `json:"required_approvals"`
	CanPush     bool     `json:"user_can_push"` // the queue's account
}

// String is the rule in words, the same for the same rule.
func (r Rule) String() string {
	cs := slices.Clone(r.Contexts)
	slices.Sort(cs)
	checks := "no check required"
	if r.StatusCheck {
		checks = "requires " + strings.Join(cs, ", ")
	}
	if !r.Protected {
		return "not protected"
	}
	return fmt.Sprintf("protected, %s, %d approvals, the queue's account may push: %v", checks, r.Approvals, r.CanPush)
}

// Rule reads a branch's protection.
func (f *Forgejo) Rule(ctx context.Context, repo, branch string) (Rule, error) {
	var r Rule
	err := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/branches/%s", esc(repo), url.PathEscape(branch)), nil, &r)
	return r, err
}

// ClosePull closes a pull request.
func (f *Forgejo) ClosePull(ctx context.Context, repo string, n int64) error {
	return f.call(ctx, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", esc(repo), n), map[string]string{"state": "closed"}, nil)
}

// Comment writes on a pull request.
func (f *Forgejo) Comment(ctx context.Context, repo string, n int64, text string) error {
	return f.call(ctx, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", esc(repo), n), map[string]string{"body": text}, nil)
}

// OpenIssue opens an issue (to tell a person something).
func (f *Forgejo) OpenIssue(ctx context.Context, repo, title, body string) error {
	return f.call(ctx, "POST", "/repos/"+esc(repo)+"/issues", map[string]string{"title": title, "body": body}, nil)
}

// FailureLog is the part that says why (Excerpt) of the log of a failed job of a failed
// workflow run on a commit, or why it can't be had: never neither, so that it is said.
func (f *Forgejo) FailureLog(ctx context.Context, repo, sha string) (string, error) {
	var rs struct {
		Runs []struct {
			ID     int64  `json:"id"`
			SHA    string `json:"commit_sha"`
			Status string `json:"status"`
		} `json:"workflow_runs"`
	}
	// page: without one Forgejo 15 ignores limit and lists every run.
	if err := f.call(ctx, "GET", fmt.Sprintf("/repos/%s/actions/runs?head_sha=%s&page=1&limit=20", esc(repo), url.QueryEscape(sha)), nil, &rs); err != nil {
		return "", err
	}
	logs := f.Logs
	if logs == "" {
		logs = f.URL
	}
	var last error
	for _, r := range rs.Runs {
		if r.SHA != sha || r.Status != "failure" {
			continue
		}
		// A bare list, as Forgejo 16 gives it.
		var jobs []struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		}
		if err := f.callAt(ctx, logs, "GET", fmt.Sprintf("/repos/%s/actions/runs/%d/jobs", esc(repo), r.ID), nil, &jobs); err != nil {
			return "", err
		}
		for _, j := range jobs {
			if j.Status != "failure" {
				continue
			}
			var log string
			err := f.callAt(ctx, logs, "GET", fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", esc(repo), j.ID), nil, &log)
			switch {
			case err != nil:
				last = err
			case strings.TrimSpace(log) == "":
				last = fmt.Errorf("job %d's log is empty", j.ID)
			default:
				return Excerpt(log, 60), nil
			}
		}
	}
	if last == nil {
		last = fmt.Errorf("the forge lists no failed job of a failed run on %s", sha)
	}
	return "", last
}

// longest is about how much of one line of a log is kept: git's progress is one line of
// thousands. Both its ends are: what says why may be at either.
const longest = 500

// What is kept after a line that names a failure: of a test's message, which Go indents under
// its name, this many lines from each end (a test logs before it fails: why is often last); and
// of a panic's trace, far enough to reach the code that panicked.
const (
	saidOfATest  = 3
	saidOfAPanic = 12
)

// compilerSays is a line of Go's compiler or vet: a file, a line and a column.
var compilerSays = regexp.MustCompile(`\.go:\d+:\d+: `)

// Excerpt is the lines of a log that say why it failed: Go's FAIL, panic and FLAKY lines and its
// compiler's, each with what follows that says why, the first and the last of them where they are more than most.
// With none, it is the log's end, not counting what the runner does after a step has failed (its
// "Post" steps).
func Excerpt(log string, most int) string {
	lines := strings.Split(strings.TrimRight(log, "\n"), "\n")
	var hit []string
	post, postFailed := 0, false
	trace := 0        // how many more lines of a panic's trace are kept
	message := false  // whether the indented lines here are a failure's message
	var said []string // that message, so far
	tell := func() {  // the message has ended: its two ends are kept
		if len(said) > 2*saidOfATest {
			said = slices.Concat(said[:saidOfATest], []string{"[…]"}, said[len(said)-saidOfATest:])
		}
		hit, said = append(hit, said...), nil
	}
	for i, l := range lines {
		bare := stripStamp(l)
		indented := strings.HasPrefix(bare, "    ") || strings.HasPrefix(bare, "\t")
		switch {
		case strings.Contains(l, "panic:"):
			tell()
			hit = append(hit, l)
			message, trace = false, saidOfAPanic
		case strings.Contains(l, "--- FAIL") || !indented && compilerSays.MatchString(bare):
			tell()
			hit = append(hit, l)
			message, trace = true, 0
		case strings.HasPrefix(strings.TrimSpace(bare), "FAIL") || strings.Contains(l, "FLAKY"):
			tell()
			hit = append(hit, l)
			message, trace = false, 0
		case trace > 0:
			trace--
			hit = append(hit, l)
		case message && indented:
			said = append(said, l)
		default:
			tell()
			message = false
		}
		if post == 0 && strings.Contains(l, "⭐ Run Post ") {
			post = i
		}
		postFailed = postFailed || strings.Contains(l, "Failure - Post ")
	}
	tell()
	switch {
	case len(hit) == 0:
		if post > 0 && !postFailed {
			lines = lines[:post]
		}
		if len(lines) > most {
			lines = lines[len(lines)-most:]
		}
		hit = lines
	case len(hit) > most:
		// The first failure with its message, and the end, where they are summed up.
		hit = slices.Concat(hit[:most/2], []string{"[…]"}, hit[len(hit)-most/2:])
	}
	for i, l := range hit {
		if len(l) > longest {
			hit[i] = strings.ToValidUTF8(l[:longest/2], "") + " [cut] " + strings.ToValidUTF8(l[len(l)-longest/2:], "")
		}
	}
	return strings.Join(hit, "\n")
}

// stripStamp drops a runner's leading timestamp.
func stripStamp(l string) string {
	if i := strings.IndexByte(l, ' '); i > 18 && i < 40 && strings.Contains(l[:i], "T") {
		return l[i+1:]
	}
	return l
}

// ReopenPull opens a closed pull request again (its check runs again: pull_request_target's
// reopened).
func (f *Forgejo) ReopenPull(ctx context.Context, repo string, n int64) error {
	return f.call(ctx, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", esc(repo), n), map[string]string{"state": "open"}, nil)
}

// Raw is any call of the API, for what the queue has no method for (tests, set-up).
func (f *Forgejo) Raw(ctx context.Context, method, path string, in, out any) error {
	return f.call(ctx, method, path, in, out)
}
