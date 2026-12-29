package queue

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"git.8bitcloud.com/bruce/merge-queue/internal/forge"
)

// weigh is what a pull request's reviews come to (docs/design.md, D10): whether as many approvers
// as are needed approve its newest commit, and the requests for changes that hold it. An
// approver's holds it when it is of the newest commit, or, whatever commit it is of, was given since
// that one was first approved by another, who hadn't seen it. One from before that is
// settled by the approval, and by whoever asked for the merge on it.
// But where the branch's protection blocks on them (Blocks), each that the forge counts holds it:
// the forge wouldn't merge it.
func (c Config) weigh(rs []forge.Review, head string) (approved bool, against []forge.Review) {
	counts := func(r forge.Review) bool {
		return slices.ContainsFunc(c.Approvers, func(a string) bool { return strings.EqualFold(a, r.User) })
	}
	last := latest(rs)
	// seen: nobody approved the commit before the request. An approval that its giver's next one took
	// the place of counts here too: the first is when the commit was looked at.
	seen := func(r forge.Review) bool {
		return !slices.ContainsFunc(rs, func(a forge.Review) bool {
			return a.Approves && a.Commit == head && counts(a) && !strings.EqualFold(a.User, r.User) && !r.At.Before(a.At)
		})
	}
	got := 0
	for _, r := range last {
		switch {
		case r.Approves:
			if counts(r) && stillOf(r, head) {
				got++
			}
		case counts(r) && (r.Commit == head || !seen(r)), c.Blocks && r.Official:
			against = append(against, r)
		}
	}
	slices.SortFunc(against, func(a, b forge.Review) int { return int(a.ID - b.ID) })
	return got >= c.Approvals, against
}

// latest is each one's latest verdict that stands, by their name in small letters.
func latest(rs []forge.Review) map[string]forge.Review {
	last := map[string]forge.Review{}
	for _, r := range rs {
		if !r.Gone {
			last[strings.ToLower(r.User)] = r
		}
	}
	return last
}

// approves: the latest verdict of one that stands is an approval of the head.
func approves(rs []forge.Review, who, head string) bool {
	r := latest(rs)[strings.ToLower(who)]
	return r.Approves && stillOf(r, head)
}

// stillOf: an approval is of the head, and the forge counts it still. Asking its giver for their review again takes it
// back there: nothing but that it no longer counts tells of it, and with it gone the forge doesn't merge.
func stillOf(r forge.Review, head string) bool {
	return r.Commit == head && !r.Stale && r.Official
}

// asShown: the merge of the first does what the pull request's diff showed whoever approved it (docs/design.md, D13). It does where
//   - the forge's timeline vouches that what each of them was shown was this commit's diff, against this branch; and
//   - the branch already stood, when that began, at the commit that git now merges the two from: that diff was from there too.
//     Else that commit may have come in with another change, which this one had and undid before; the diff was from
//     further back and couldn't say so, and the merge would undo it in the branch.
//
// Asked of the branch itself, not of the trial: the trials' own merges of those ahead aren't the ones it got.
func (q *Queue) asShown(ctx context.Context, e *Entry) (bool, error) {
	base, at, err := q.G.Parted(ctx, q.s.Main, e.Head)
	if err != nil {
		return false, err
	}
	rs, err := q.F.Reviews(ctx, q.C.Repo, e.Number)
	if err != nil {
		return false, err
	}
	var stand []int64
	for _, r := range rs {
		if r.Approves && !r.Gone && stillOf(r, e.Head) {
			stand = append(stand, r.ID)
		}
	}
	s, err := q.F.Shown(ctx, q.C.Repo, e.Number, e.Head, stand)
	if err != nil {
		return false, err
	}
	b := q.C.Branch
	var why string
	switch {
	case s.Gap:
		why = fmt.Sprintf("It was closed for a time, or pointed at another branch than %s. The forge doesn't say which commit's diff it has shown since, or against what.", b)
	case s.From.IsZero():
		why = "The forge doesn't say that its newest commit had come when it was approved."
	case base == "":
		why = fmt.Sprintf("It shares commits with %s that came in there with another change, or has taken %s in more than once with another in between, so what git merges it from isn't one place where %s itself has stood.", b, b, b)
	case at.Add(q.C.margin()).After(s.From):
		why = fmt.Sprintf("Git merges it from %s, where %s was only from %s on, and its newest commit had come here by then, or within %s.", short(base), b, at.UTC().Format(time.RFC3339), q.C.margin())
	default:
		return true, nil
	}
	q.fail(ctx, 0, "failed", "what its merge does may not be what was shown when it was approved",
		fmt.Sprintf("%s So another diff may have been approved than what the merge does. If this branch holds an older state of something that %s has, that diff didn't show it, and the merge would put it back, with no conflict. %s", why, b, q.anew(s.Gap)))
	return false, nil
}

// anew is what to do for a diff that the forge vouches for (forge.Shown): a push, or, with a gap in its record, another pull request.
func (q *Queue) anew(gap bool) string {
	b := q.C.Branch
	if gap { // for good: a push after it doesn't mend that
		return fmt.Sprintf("No push mends that here. So close this one, merge %s into the branch, see in the diff against %s that it changes what it is meant to and nothing else, and open another pull request from it, to be approved there for what it does.", b, b)
	}
	return fmt.Sprintf("Merge %s into the branch (if there is nothing to merge, make an empty commit: git commit --allow-empty), see in the diff against %s that it changes what it is meant to and nothing else, and push: the new commit is then approved for what it does.", b, b)
}

// guarded: the first, passed, may be let go for all that Guards says. What it changes at their paths is read from its
// trial, which is the merge that is about to be made; one that lacks an approval leaves (docs/design.md, D12). Theirs is
// one of the newest commit, or an earlier yes that still holds for what is at those paths (stillYes).
func (q *Queue) guarded(ctx context.Context, e *Entry) (bool, error) {
	e.LetBy = nil
	for _, g := range q.C.Guards {
		var at []string
		for _, p := range g.Paths {
			if changes, err := q.G.Changes(ctx, e.Trial, []string{p}); err != nil {
				return false, err
			} else if changes {
				at = append(at, p)
			}
		}
		if len(at) == 0 {
			continue
		}
		rs, err := q.F.Reviews(ctx, q.C.Repo, e.Number)
		if err != nil {
			return false, err
		}
		if approves(rs, g.By, e.Head) {
			e.LetBy = append(e.LetBy, g.By)
			continue
		}
		if still, err := q.stillYes(ctx, e, g, rs); err != nil {
			return false, err
		} else if still {
			e.LetBy = append(e.LetBy, g.By)
			q.logf("#%d: %s's earlier yes holds: it does the same as then to %s", e.Number, g.By, strings.Join(at, ", "))
			continue
		}
		p, err := q.F.Pull(ctx, q.C.Repo, e.Number)
		if err != nil {
			return false, err
		}
		what := strings.Join(at, ", ")
		how := fmt.Sprintf("Its own changes may not show it: %s may have moved a file there that this one changes, or have taken in a commit that this one undoes. "+
			"So merge %s into the branch, see what it changes there, and push: %s is to approve what is left of it.", q.C.Branch, q.C.Branch, g.By)
		if strings.EqualFold(p.User, g.By) {
			how = fmt.Sprintf("It is %s's own, and the forge takes nobody's approval of their own pull request. So close this one, then have another account open one with the same commits, for %s to approve: "+
				"left open, this one may be merged by the forge when the other has passed, since they share the commit.", g.By, g.By)
		}
		q.fail(ctx, 0, "failed", fmt.Sprintf("as it merges it changes %s, and %s hasn't approved it", what, g.By),
			fmt.Sprintf("Merged onto %s as that is now, it changes %s. What changes that goes in only with %s's own approval, of the pull request's newest commit or of an earlier one that did just the same there, and there is none. %s", q.C.Branch, what, g.By, how))
		return false, nil
	}
	return true, nil
}

// stillYes: they approved an earlier commit, haven't said otherwise since, and the merge does at those paths what
// that commit did as they were shown it, by git's hashes of what is there before and after, or leaves it as they approved it. So however much else has moved, and
// however often the branch was merged in, their yes to that is to what goes in (docs/design.md, D12). As they were shown it: the commit
// parts from the branch in one place, where the branch had stood already when it came (as D13 asks of the newest).
func (q *Queue) stillYes(ctx context.Context, e *Entry, g Guard, rs []forge.Review) (bool, error) {
	yes, from, err := q.F.Yes(ctx, q.C.Repo, e.Number, g.By, rs)
	if err != nil || yes == "" || yes == e.Head {
		return false, err
	}
	if here, err := q.G.Bring(ctx, yes); err != nil || !here {
		return false, err
	}
	base, at, err := q.G.Parted(ctx, q.s.Main, yes)
	if err != nil || base == "" || at.Add(q.C.margin()).After(from) {
		return false, err
	}
	return q.G.Same(ctx, base, yes, e.Trial, g.Paths)
}

// whose names those whose requests they are: "ann's request", "ann's and bruce's requests".
func whose(rs []forge.Review) string {
	var who []string
	for _, r := range rs {
		if u := r.User + "'s"; !slices.Contains(who, u) {
			who = append(who, u)
		}
	}
	if len(who) == 1 {
		return who[0] + " request"
	}
	return strings.Join(who, " and ") + " requests"
}

func holds(rs []forge.Review) string { return whose(rs) + " for changes: it waits for that" }

// sayAgainst says on a pull request whose merge is asked for that it isn't in the queue, and whose
// request for changes holds it: once for each time that its merge is asked for, and each request.
func (q *Queue) sayAgainst(ctx context.Context, p forge.Pull, asked time.Time, against []forge.Review) {
	key := fmt.Sprintf("against@%d@%s@%d", p.Number, p.Head, asked.Unix())
	long := ""
	for _, r := range against {
		key += fmt.Sprintf("@%d", r.ID)
		switch {
		case r.Commit == p.Head:
			long += fmt.Sprintf("%s asked for changes to this very commit. A newer commit settles that, once it is approved and its merge asked for; or %s does, by approving this one", r.User, r.User)
		case q.C.Blocks:
			long += fmt.Sprintf("%s asked for changes to %s, an older commit. The forge keeps that through every push, and the protection of %s blocks on it, so the forge wouldn't merge this one. Only %s settles it, by another review", r.User, short(r.Commit), q.C.Branch, r.User)
		default:
			long += fmt.Sprintf("%s asked for changes (to %s, an older commit) after this commit was approved, so whoever approved it hadn't seen that. A newer commit settles that, once it is approved and its merge asked for; or %s does, by approving this one", r.User, short(r.Commit), r.User)
		}
		long += ", or an administrator, by dismissing the request.\n\n"
	}
	if q.s.Told[key] {
		return
	}
	// The comment before the status, as in say.
	if err := q.F.Comment(ctx, q.C.Repo, p.Number, fmt.Sprintf("**Not in the merge queue: %s.**\n\n%sNothing is checked until then. "+
		"If the request is taken back or answered with an approval, this commit joins by itself.", holds(against), long)); err != nil {
		q.logf("#%d: can't comment: %v", p.Number, err)
		return // said at a later look
	}
	if q.s.Told == nil {
		q.s.Told = map[string]bool{}
	}
	q.s.Told[key] = true
	q.s.Untold = append(q.s.Untold, Notice{Title: fmt.Sprintf("that #%d doesn't join", p.Number), Number: p.Number, Head: p.Head,
		Status: &forge.Status{Context: q.C.Context, State: "failure", Description: holds(against), TargetURL: q.C.Page}})
	q.logf("#%d doesn't join: %s", p.Number, holds(against))
}

// unmerged is why the forge didn't merge one that passed, as far as can be told, in short and at length.
func (q *Queue) unmerged(ctx context.Context, e Entry) (string, string) {
	long := fmt.Sprintf("It passed, and its status was set, but the forge didn't merge it within %s", q.C.release())
	rs, err := q.F.Reviews(ctx, q.C.Repo, e.Number)
	if err != nil {
		q.logf("#%d: its reviews can't be read: %v", e.Number, err)
	}
	if rs = slices.DeleteFunc(rs, func(r forge.Review) bool { return r.Approves || r.Gone || !r.Official }); len(rs) > 0 {
		return "the forge didn't merge it after it passed: it still counts " + whose(rs) + " for changes",
			fmt.Sprintf("%s: it still counts %s for changes. It keeps one through every push, until whoever gave it reviews again, and refuses the merge where the protection of %s blocks on rejected reviews. "+
				"Sent again as it is, the same would happen. If the protection is meant to block, the queue is to be told (block_on_rejected_reviews in its configuration): then it keeps such a one out, unchecked.", long, whose(rs), q.C.Branch)
	}
	return "the forge didn't merge it after it passed", long + ": is it still approved, and its merge asked for, by someone who may merge?"
}

// unapprovedWait is how long after its merge was asked for one is given to be approved, before it is said that it lacks that:
// many ask first and approve next.
const unapprovedWait = time.Minute

// sayUnapproved says on a pull request whose merge is asked for that it isn't in the queue, for its approval is of an older
// commit. Not where an approver's last word was a request for changes. The status waits, as the pull request does: nothing failed.
// The forge says nothing of that: after a push that merges its branch in, it may show the old approval as if it
// counted, and its page only waits for the queue's status (docs/design.md, D14). One that no approver ever approved is left
// alone: there the forge's page says what is missing. Once for each commit and time that its merge is asked for.
func (q *Queue) sayUnapproved(ctx context.Context, p forge.Pull, asked time.Time, rs []forge.Review) {
	last := map[string]forge.Review{} // each approver's last word, dismissed (by a push) or not
	for _, r := range rs {
		if !slices.ContainsFunc(q.C.Approvers, func(a string) bool { return strings.EqualFold(a, r.User) }) {
			continue
		}
		if r.Approves && r.Commit == p.Head {
			return // it was approved, and that was taken back, or isn't enough: not what this says
		}
		last[strings.ToLower(r.User)] = r
	}
	var old *forge.Review
	for _, r := range last {
		if r.Approves && (old == nil || r.ID > old.ID) {
			old = &r
		}
	}
	key := fmt.Sprintf("unapproved@%d@%s@%d", p.Number, p.Head, asked.Unix())
	if old == nil || q.s.Told[key] || q.now().Sub(asked) < q.C.approveIn() {
		return
	}
	// The comment before the status, as in say.
	if err := q.F.Comment(ctx, q.C.Repo, p.Number, fmt.Sprintf("**Not in the merge queue: its newest commit, %s, needs an approval.**\n\n"+
		"%s approved %s, an older commit. The page may still show that approval, but only one of the newest commit counts. "+
		"Once this commit is approved it joins by itself: its merge is asked for already. Updating the branch again would take another approval, and isn't needed: the queue checks it on the newest %s.",
		short(p.Head), old.User, short(old.Commit), q.C.Branch)); err != nil {
		q.logf("#%d: can't comment: %v", p.Number, err)
		return // said at a later look
	}
	if q.s.Told == nil {
		q.s.Told = map[string]bool{}
	}
	q.s.Told[key] = true
	q.s.Untold = append(q.s.Untold, Notice{Title: fmt.Sprintf("that #%d needs an approval", p.Number), Number: p.Number, Head: p.Head,
		Status: &forge.Status{Context: q.C.Context, State: "pending", Description: "not in the queue: its newest commit needs an approval", TargetURL: q.C.Page}})
}
