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

// guarded: the first, passed, may be let go for all that Guards says. What it changes at their paths is read from its
// trial, which is the merge that is about to be made; one that lacks an approval leaves (docs/design.md, D12).
func (q *Queue) guarded(ctx context.Context, e *Entry) (bool, error) {
	e.LetBy = nil
	if len(q.C.Guards) == 0 {
		return true, nil
	}
	if here, err := q.G.Has(ctx, e.Trial); err != nil {
		return false, err
	} else if !here {
		q.resetFrom(0) // lost from the cache: made again at the next look
		return false, nil
	}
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
			fmt.Sprintf("Merged onto %s as that is now, it changes %s. What changes that goes in only with %s's own approval of the pull request's newest commit, and there is none. %s", q.C.Branch, what, g.By, how))
		return false, nil
	}
	return true, nil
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
	if rs = slices.DeleteFunc(rs, func(r forge.Review) bool { return r.Approves || !r.Official }); len(rs) > 0 {
		return "the forge didn't merge it after it passed: it still counts " + whose(rs) + " for changes",
			fmt.Sprintf("%s: it still counts %s for changes. It keeps one through every push, until whoever gave it reviews again, and refuses the merge where the protection of %s blocks on rejected reviews. "+
				"Sent again as it is, the same would happen. If the protection is meant to block, the queue is to be told (block_on_rejected_reviews in its configuration): then it keeps such a one out, unchecked.", long, whose(rs), q.C.Branch)
	}
	return "the forge didn't merge it after it passed", long + ": is it still approved, and its merge asked for, by someone who may merge?"
}
