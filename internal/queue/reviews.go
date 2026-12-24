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
// approver's holds it when it is of the newest commit, or was given since the merge was asked for,
// whatever commit it is of: whoever let it go hadn't seen it. One of an older commit, from before
// that, is settled: the approval of the newest commit, and the asking for its merge, came after it.
// But where the branch's protection blocks on them (Blocks), each that the forge counts holds it:
// the forge wouldn't merge it.
func (c Config) weigh(rs []forge.Review, head string, asked time.Time) (approved bool, against []forge.Review) {
	last := map[string]forge.Review{} // each one's latest verdict
	for _, r := range rs {
		last[strings.ToLower(r.User)] = r
	}
	got := 0
	for _, r := range last {
		counts := slices.ContainsFunc(c.Approvers, func(a string) bool { return strings.EqualFold(a, r.User) })
		switch {
		case r.Approves:
			if counts && r.Commit == head && !r.Stale {
				got++
			}
		case counts && (r.Commit == head || !r.At.Before(asked)), c.Blocks && r.Official:
			against = append(against, r)
		}
	}
	slices.SortFunc(against, func(a, b forge.Review) int { return int(a.ID - b.ID) })
	return got >= c.Approvals, against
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
			long += fmt.Sprintf("%s asked for changes (to %s, an older commit) after the merge was asked for, so whoever let this commit go hadn't seen it. A newer commit settles that, once it is approved and its merge asked for; or %s does, by approving this one", r.User, short(r.Commit), r.User)
		}
		long += ", or an administrator, by dismissing the request.\n\n"
	}
	if q.s.Told[key] {
		return
	}
	// The comment before the status, as in fail.
	if err := q.F.Comment(ctx, q.C.Repo, p.Number, fmt.Sprintf("**Not in the merge queue: %s.**\n\n%sNothing is checked until then. "+
		"If the request is taken back or answered with an approval, this commit joins by itself.", holds(against), long)); err != nil {
		q.logf("#%d: can't comment: %v", p.Number, err)
		return // said at a later look
	}
	if q.s.Told == nil {
		q.s.Told = map[string]bool{}
	}
	q.s.Told[key] = true
	if err := q.F.SetStatus(ctx, q.C.Repo, p.Head, forge.Status{Context: q.C.Context, State: "failure", Description: holds(against), TargetURL: q.C.Page}); err != nil {
		q.logf("#%d: its status can't be set: %v", p.Number, err)
	}
	q.logf("#%d doesn't join: %s", p.Number, holds(against))
}

// unmerged is why the forge didn't merge one that passed, as far as can be told, in short and at length.
func (q *Queue) unmerged(ctx context.Context, e Entry) (string, string) {
	long := fmt.Sprintf("It passed, and its status was set, but the forge didn't merge it within %s", releaseWait)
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
