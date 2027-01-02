# How the merge queue is built, and why

What it is for: [requirements.md](requirements.md). Bruce's decisions of 2026-12-20, through
the operator: a plain queue, pipelined, checked at merge time; enforced by the forge for
everyone; a service of its own, apart from AAE.

## The loop

One `Queue` for each protected branch (`internal/queue`), kept as a JSON file. Every 30 s:

1. **Those in it, as they are now.** A pull request leaves when it is closed, merged, its
   branch moved (a new commit: it joins again, at the end, when that is approved and its
   merge asked for), it is a draft, its merge is no longer asked for, or its approval is gone.
   Those behind one that leaves were made with it in, so their trials are made again.
2. **The branch moved by anything but the queue** (a merge past it, an override): everyone's
   trial is made again on the branch as it is, and Bruce is told each time, by an
   issue (step 8 says how it is kept until it is told). A merge of the queue's own is told apart by its tree (below).
3. **Who joins.** An open pull request into the branch whose merge is asked for, "Merge when
   checks succeed", approved as the forge counts it (by the approvers, on its newest commit), with
   no request for changes that holds it (D10), not a draft, in the order asked. Its merge must have been asked
   for since its newest push, and since it was last closed or pointed at another branch (D8). One that
   failed joins again only when its merge is asked again after it failed, at the same commit or
   a newer one. A queue that would let in what nobody checked or approved (no `checks`, `approvals` under 1), or
   never anything (fewer `approvers` than `approvals`), is refused at the start.
4. **Trials.** For each of the first `at_once` (2) without one: the trial of the one ahead (or
   the branch), with this one merged in (`git merge-tree`, then a merge commit whose parents
   are those two, as the forge's own merge makes), pushed to `mq/<branch>/<number>` in the
   trials account's fork (D7). A conflict takes it out, said on it. The first push opens a pull
   request from that branch into the branch: **the check pull request**, titled
   "merge-queue check of #N (automatic: ignore it, it closes by itself)", the trials account's own. If the forge made it
   and the reply was lost, the next look finds it open (409) and takes it. Later trials are pushed to the same branch, so
   the repository's check (pr.yml's `concurrency`) ends the one before. A conflict with one ahead that
   hasn't passed doesn't take it out yet (step 5), and nothing is tried behind one so held.
   A conflict is what git calls one (`merge-tree` ends with 1), or no history in common with the
   branch. Any other failure of git (a full disk, an object lost from the cache) takes nothing
   out: the look says it, on the page too, and the next one tries again.
   A trial is made from the forge's own copy of a pull request (`refs/pull/N/head`), and joining goes by the head that the forge's API names. The two differ for a second or two after a push, and
   for good where the forge never takes the push in (the facts below say when). Nothing behind such a one can be tried, so it may stay a minute (`takenWait`); then it leaves, status `failure`,
   and is told what works: a push, or, as in D13 where the forge's record has a gap, another pull request. (Until 2026-12-27 it stayed for ever, and every merge behind it with it: AAE's t-4794.)
   One with no such copy at all is treated the same.
5. **Checks.** A trial passes when each of `checks` (`pr / check (pull_request_target)`), and each of
   `checks_if_changed` that its pull request needs (D11), is `success` on its commit. What goes wrong with a trial (its check fails, or in
   step 4 it conflicts) counts against its pull request only when all those ahead of it have
   passed, or it is at the front; a check behind can end before the one it was made on (2026-12-23:
   #736 was thrown out for #692's fault). Until then it is **held**: it keeps its place, its status
   stays `pending` and says so, as the page does. One ahead leaves: its trial is made again without that
   one. Those ahead pass: it is taken out. Which it is is read again at each look, so a check
   run again by hand counts as it then is. Taken out: status `failure` on its head, and a
   comment with the check and the part of the log that says why, or why the log couldn't be read
   (D9). Both are kept with the queue until the forge has taken them, as step 8's issues are: the comment first, then
   the status, since whoever is told by the status (AAE) reads the comment then. So while the comment is refused, the status
   still says `pending`, and the page says what couldn't be told. Let go when the forge answers that the pull request
   or its commit is gone (404); the status also when its commit is in the queue, by the same pull request or another: a status is the commit's, so it would take away that one's pass. (Until 2026-12-27 one failed call lost the
   comment, or the status: AAE's t-4603.) The forge keeps its scheduled
   merge, which no longer counts (D8). No result in `timeout` (90 min; one of `checks_if_changed` may have its own): the check pull request is closed and opened again, so
   the check runs once more; none again: taken out, said.
6. **Release.** The first, passed on a tree that is the branch's now, gets the queue's status
   `merge-queue`: `success` on its own head, saying what it passed as and where; but one whose trial changes what only one
   person lets in, without their approval, is taken out instead (D12), and so is one whose merge may do what its diff didn't show when it was approved (D13). The forge's
   own scheduled merge then merges it, as whoever asked, by its own merge commit. Not merged in
   15 min: taken out, said, with whose request for changes the forge still counts, if one is.
   **None leaves with that `success`:** the forge keeps a request to merge through a closing, a
   draft and any time, so it would merge one that has left as soon as nothing else stopped it, past the queue
   and unchecked on what the branch is by then. So whatever takes one out (closed, a draft, a request for changes, its
   time, a check that fails after the branch has moved), its status is taken back first (`Entry.Green`, `takeBack`). While the forge
   doesn't take that call, it keeps its place and the next look tries again.
7. **Merged.** Its merge commit's tree is compared with its trial's. The same: the branch is
   what was checked, and those behind stand as they were made (no check again). Not the same:
   they are made again on the branch. A comment on it, kept until it is taken (step 5), says what it was checked as, and where.

Each step goes on whatever the one before met: a trial that can't be made now doesn't keep a
passed front from its merge. One pull request that can't be read (the forge answers an error
for it, its schedule, its approval or its reviews) is left as it is for that look, and the error
is logged; the others go on. The forge answering 404 for it means it is gone: it leaves. A
passed front whose standing couldn't be read in a look isn't let go in that look: what wasn't
read (an approval taken back, someone asking for changes) may be what stops it.

8. **The rule.** Each look reads the branch's protection as a writer may (`GET
   /branches/<branch>`: protected, the checks it requires, the approvals, whether the queue's
   account may push). Each change is said to
   `tell` by an issue, also one back to a rule told of before, and so is a first look at a rule that
   doesn't require `merge-queue`. The rule as last seen is kept, so one that stays is said once.
   **What is to be told is kept with the queue** (`State.Untold`) as it is noticed, and each look, also one that
   failed, opens the issues still to be opened (and says what steps 5 and 7 have to say), until the forge has taken each. Until then the page and the journal
   say what couldn't be told. An issue, or a comment, that the forge made and whose reply was lost is made again at the next look, until a reply comes. (Until
   2026-12-27 a protection taken away a second time was not told, since each rule was told once for ever,
   and one failed call lost the notice: AAE's t-4598.) Whom the rule applies to and who may push only the
   repository's administrators can read: the owner's reconcile (the homelab's) keeps those,
   puts them back and says so.

The others get a `pending` `merge-queue` status that says where they are, and one that leaves
without failing, that it left and why (kept until it is taken, as in step 5). The page (`/`, and
`/status.json` for AAE's page) shows each queue in order, what each is doing, and the last 20
that left, with why.

## Decisions

- **D1 Our own small service, not gitea-mq or shunt** (2026-12-20). Both test a temporary
  branch pushed into the repository itself, checked by a `push` workflow. A push runs the
  workflow file of the pushed commit, which the pull request can change, with the repository's
  write token, its secrets, and an identity that may ask the runner for more than the internet.
  Today a pull request's code gets a token that only reads, no identity, and main's copy of the
  workflow (`pull_request_target`). Keeping that (REQ-9) needs the trial checked as a pull request from a
  fork, which neither does. Besides: gitea-mq checks one at a time (its several at once is a
  batch, landed by a fast-forward, which Bruce turned down), and needs PostgreSQL; shunt
  batches and bisects, and needs repository admin. Taken from them: the gate is a required
  status of the queue's own, and the forge's own "merge when checks succeed" merges (gitea-mq,
  shunt); auto-merge is seen only in the issue timeline (`pull_scheduled_merge`,
  `pull_cancel_scheduled_merge`), the newest wins (shunt); a pushed pull request leaves; a
  draft doesn't join; a check that doesn't report is retried, then failed (gitea-mq's timeout);
  "block on outdated branch" stays off, so the queue decides (shunt); landing never runs ahead
  of an earlier one (shunt).
- **D2 The gate is the forge's.** Main's protection requires `merge-queue` alone (not
  `pr / check`, which an agent's pushed commit fails on purpose: it is checked here instead),
  for administrators too, and nobody pushes to main. So the merge button refuses everyone until
  the queue has passed the pull request, whoever asked and through whatever tool.
- **D3 Who can open the gate.** Forgejo 15 lets any account with write on the repository set
  any status: it can't limit a required status to one writer. Nor does it keep a token that
  writes from the check of a branch in the repository itself. Ours does both since January 2027, by a
  patch (the homelab's `hosts/forgejo/checks-own-word.patch`): a status that a rule asks for comes only
  from the user of its name, here the queue's account, or from an administrator; and a pull request's job only
  reads. On a forge without it, whoever may write can open the gate. Deploy keys can't. A forge administrator can also merge past any
  protection (`force_merge`: Forgejo 15.0.13 lets an instance administrator through whatever
  `apply_to_admins` says, `services/pull/check.go`). So every way round is seen instead: a
  commit on the branch that the queue didn't let in is told to Bruce, and the queue checks the
  rest again on it.
- **D4 The override sets the status, never lifts the rule.** `merge-queue override -repo R -pr N
  -reason "..."`, with the token of whoever gives it (on our forge an administrator, D3), writes the reason on the pull request
  first, then sets `merge-queue` `success` on its head: one named pull request, deliberate, on
  the record under that person's name, and nothing to put back, since the rule never moved. A
  commit that must go in is made a pull request first. It works while the queue is down.
- **D5 Trials are merge commits made like the forge's.** `git merge-tree --write-tree` (no
  working tree) and `commit-tree` with the two parents; so the forge's merge of the same two
  commits has the same tree, and the comparison in step 7 holds unless the branch moved.
- **D6 Kept on disk, re-read on start.** The queue's order, trials and check pull requests are a
  JSON file; a trial lost from git's cache is made again. A restart goes on where it was.
- **D7 Two accounts: one writes the status, one opens the checks.** The status needs write on the
  repository. A pull request from a writer's fork is trusted by the forge: its `pull_request`
  workflows, the trial's own (which the pull request under test may have changed), would start
  without anyone approving them. So the trials, their fork and their check pull requests are a
  second account's, which only reads the repository: a workflow of the trial's own that a pull
  request starts waits for a person's approval, as any reader's fork's does, while pr.yml
  (`pull_request_target`, main's copy) runs as it does for any pull request. The queue's
  account (write) only reads, sets statuses and comments.
  The trials account must be **restricted** as well as a reader: Forgejo 15 (`services/actions/
  trust.go`) trusts a fork pull request's poster with Actions when it can write the Actions unit
  (implicitly) or was marked "always trust" on the repository (explicitly), and a restricted
  user can never be marked so. A "trust once" approval approves only the runs then waiting on
  that pull request; a later push to it (the next trial) is the trials account's, not trusted,
  so its runs wait again. So no one approval lets later trials' own workflows run.
- **D8 A request to merge is for one commit** (2026-12-22, AAE's t-2186). The forge schedules a
  merge for a pull request, not for a commit: it keeps the schedule through a failed check, a
  conflict and any push. Taken at the forge's word, a pull request that had left the queue joined
  again as soon as its new commit was approved, before anybody had asked for that commit's merge:
  AAE's merge judge, who decides whether Bruce must see it, was still being asked (#494, #508,
  #540). The queue used to cancel the schedule as one left, and couldn't: every time the forge
  answered 403, since only the one who asked or one who may merge may cancel, and the queue's
  account is neither (D7). Nor would that have mended a push from outside the queue. So the queue
  reads the request against the timeline: a push (`pull_push`), a change of the branch it
  merges into (`change_target_branch`) or its closing (`close`; the forge notes no push to a closed
  one) after it ends it. Nothing need be cancelled, and the
  queue's account needs no more rights. To ask again, the old schedule is cancelled first (the
  forge refuses a second, 409) by whoever may merge, whoever made it: AAE's boundary does that as
  it asks; a person does it by the button on the forge's page. A merge asked for in the moment
  between a push and the forge noting it in the timeline counts as before the push: ask again.

- **D9 Where a failed check's log is asked, and that it is said when there is none** (2026-12-23,
  AAE's t-2489). A run's jobs (a bare list) and a job's whole log are two calls Forgejo has from
  16: `GET .../actions/runs/{run}/jobs` and `.../actions/jobs/{job}/logs`. The real forge is 15.
  There a service beside it serves the two, at 16's addresses and in its shapes, and the web
  server in front of the forge routes them to it; the forge's own port, where the queue asks
  everything else, answers 404. So `logs` names where those two are asked (empty: the forge,
  right from 16 on). The excerpt is the log's `FAIL`, `panic:` and `FLAKY` lines and the Go
  compiler's (`file.go:line:column:`), each with what follows that says why (the first and last
  three lines of a test's indented message, a panic's trace), the first and the last of
  them where there are too many; with none, the end of what ran before the runner's cleanup. A
  line past 500 bytes keeps both its ends. Until this, no comment ever
  had a log: the queue got the 404, and said nothing of it; and it read the jobs as
  `{"jobs": []}`, which no Forgejo gives. The calls were written as supposed, and only stood in
  for in the tests (Actions are off on the throwaway forge). So a log that can't be read is said,
  on the pull request and in the journal, and the replies the tests give are copies of real ones.
- **D10 Which request for changes holds a pull request** (2026-12-24, AAE's t-3405). A push makes the
  forge dismiss approvals, not requests for changes: such a one is only marked stale, and counts until
  its giver reviews again or it is dismissed. With `block_on_rejected_reviews` in the protection the forge then refuses
  the merge, whoever approved the mend. The queue took a push to end them, so it checked AAE's #911, which
  passed, and the forge never merged it; "is it still approved?" was all that was said. Bruce chose
  that a mend, reviewed and let go, settles a request, so the protection of the branches we keep doesn't block on
  them, and the queue holds what is left of it (`Config.weigh`, `internal/queue/reviews.go`). An approver's request holds a pull request:
  - when it is of the newest commit, whoever else approves that one;
  - when it was given after another approved the newest commit, whatever commit it is of: a page opened
    before the push gives it on the older one, and whoever approved this one hadn't seen it. The first approval
    counts, also when its giver has approved again since (AAE's judge posts as its reviewer, which dismisses the
    reviewer's own). When it was given is when it was sent: the forge's `submitted_at` is when a review was
    begun, for one with line comments the first of them; sending it moves `updated_at`.

  One already in the queue leaves. One that was let go, and that the forge hasn't merged yet, is stopped: its status
  is taken back (step 6).
  A request is settled by a newer commit, approved after it, or by its giver's approval, or by its
  dismissal. Whose it is is said on the pull request, by a comment and the status `failure`, once each time the merge
  is asked for. The pull request joins by itself when the request is lifted; one that was stopped is asked for again.
  **An approval counts here while the forge counts it** (`official`; 2026-12-27, AAE's t-4674). Asking its giver for their review again
  takes it back there, and nothing else tells of it: not dismissed, not stale. The queue went on counting it, so one so taken back kept its
  place, was checked and let go, and the forge refused it until its time to merge ran out (15 minutes, everything behind it waiting). Now it leaves, from
  its place or let go. AAE takes back its reviewer's approval so when a person has said something since.
  Where a protection does block on them, `block_on_rejected_reviews` in the queue's configuration says so, since the
  queue's account can't read it (403; `GET /branches/<branch>` leaves it out). Then every request the forge
  counts (`official`) holds, and no check is spent. If the two disagree, one that passed isn't merged,
  and what is said on it names the request and this setting.

- **D11 A check only some need: the queue works out which, from the trial** (2026-12-25, AAE's t-4132). Each of
  `checks_if_changed` is a status and the paths it is for. A trial needs it when it differs from its first parent
  (the branch, or the trial ahead) at one of them: its own pull request's change, as it merges, not that of one ahead,
  which has passed its own before this one's turn. `git diff --no-renames`, so a file moved away counts; a path is
  a file or a directory, never a pattern, though the workflow's own may be (`machine/**` there is `machine` here). It is asked at each look, so a new configuration counts for trials already made, but for one
  that has passed. A path that can match nothing (a pattern, a slash at an end) stops the queue at its start: it would let in what it was to hold.
  The repository's side is a workflow of its own with `on.pull_request_target.paths`, which the forge applies itself, so for the others nothing starts.
  **It may have a time limit of its own** (`timeout`), since the wait for a rare machine counts too: AAE's waits for one slot that others use, 14 minutes at
  the median and 80 at the worst of 149 jobs (2026-12-24 and 25), and then takes 25. The others keep theirs, so that one that is lost is still noticed soon.
  Not a second job in pr.yml: Forgejo 15 leaves a job's `if:` to the runner (`services/actions/job_emitter.go`), so
  a job that has nothing to do still waits for a machine with its label, and every merge with it.
  Not "whatever status is there must pass": a workflow that didn't start leaves none, and the pull request would
  go in unchecked. So the paths are written twice, in the workflow and here. One missing in the workflow stops such a merge (no result, step 5, and which
  check is said); **one missing here lets it in**, so the queue's list is the one that counts. The workflow also starts for a trial
  with such a change ahead of it (the forge compares with the branch): the queue doesn't wait for that one, and the
  workflow does well to end at once when `HEAD^1..HEAD` changes none of them.

- **D12 What only one person lets in is read from the trial, as it is let go** (2026-12-26, AAE's t-4443). Each of `approval_if_changed` is a
  person (`by`) and paths, as D11's. When the first has passed and is about to get its `success`, its trial is held against the trial's first parent, which is the branch
  now: where they differ at one of the paths, `by`'s latest verdict must be an approval of the head, or an earlier yes that still holds (below). Else it leaves, and is told to merge the branch in, which makes its own
  changes show what it does there.
  The forge knows nothing of that approval, so while one that was let go isn't merged yet, each look holds it against the approval again, as D10 does for a request for changes.
  *Why the trial:* it is the merge commit the forge is about to make (D5, step 7), so nothing is guessed. (Asked for as a rebase, it isn't: each commit is put on the branch by itself, and one
  may bring in what a later merge commit of the pull request took out. So whoever asks is to ask for a merge commit, as AAE's boundary does; a person on the forge can ask for the other, where the repository allows it.) A pull request's own diff doesn't say it: git puts a change of a file into the
  place the branch has moved it to, and a branch that holds another's commit and undoes it shows neither. *Why as it is let go, and not as the trial is made:* the approval may be given or taken
  back meanwhile, and one checked behind others is only then on the branch as it is. A check is spent on one that then leaves; whoever asks for the merge (AAE's boundary) looks before,
  by the same comparison, so that is rare. *Why not left to whoever asks:* they look before the pull request joins, and others go in ahead of it.
  *An earlier yes holds for what it was about* (2026-12-27, AAE's t-3929; until then every push took it, so AAE's #1871 came to Bruce four times with the same change of these files). `by`'s last word is an approval of an
  earlier commit, which they didn't take back (a push has the forge dismiss it, which is no word of theirs), and the trial does at these paths just what that commit did: each file goes from the same content to the same, by git's
  modes and hashes (`Git.Same`), or is in the branch by now as they approved it, and none is made a link, whose content is elsewhere. So it stands however often the branch is merged in, or it is put on it anew, and whatever else the pull request changes: that is for the approvals every commit
  needs. It doesn't once one of these files is another in the pull request, or in the branch, since. It has no end by time: put back in the branch to what it was, the file can be changed again on the old yes. *What they were shown* must be known, as in D13: the pull request was never closed or pointed at another branch, and that commit parts from the branch in one place
  where the branch had stood before it came. Else one could take in another's open change and undo it, which the diff didn't show, and have the same hashes once that is in. AAE's boundary finds the same before one joins (its `pulldelta.Keeps`): **change both**, or it lets one through that is sent back here each time.
  The paths are written here and, for AAE, in its `guardedFiles`. One missing here is still looked at there, when the merge is asked for.
  The person's own pull request: the forge takes nobody's approval of their own, so it leaves, and is told to close it and have another account open it: the two share the commit, and
  the queue's `success` on it would have the forge merge whichever still has its request. An override (D4) passes this too, and is kept to
  the person by who has the right to set a status there, not by the queue (D3).

- **D13 What merges is what was shown** (2026-12-27, AAE's t-4757). An approval is recorded as one of a commit, but what was looked at is a diff, and the forge doesn't hold that diff to be what the merge does.
  A branch could take in another open change with `git merge -s ours`, keeping nothing of it. Its diff said nothing of that, truthfully: the other change wasn't in the branch yet. That one goes in, git's merge base
  is now that change's commit, and the merge puts back what was there before it, with no conflict, no new commit, and the approval still standing. On purpose or by accident, and in the queue between two
  that are in it at once. So as the first is let go, beside D12 (`asShown`):
  1. **The diff that each approver was shown is known,** by the forge's timeline (`Forgejo.Shown`): it was never closed, nor pointed at another branch; the last push noted there (`pull_push`) brought the head; and each approval of it that stands was sent after a push had first named it.
     Out of a closing the two can part with nothing noted, and the approval stands: a commit pushed while it is closed is its head once it is open again, and the forge may still show the diff of the one before; closed and opened
     once more, the forge may take that commit up, and say nothing. Pointed at another branch (`change_target_branch`), its diff was another. A noted push afterwards mends none of it, since whoever was shown the other diff may send their approval after that push.
     So such a one is told to be closed for good, and another opened. Nothing is guessed from single events: what isn't vouched for doesn't count.
  2. **And the merge is made from where that diff was measured:** the head and the branch as it is have one merge base, by who is whose parent; the branch itself has stood there (on its line of first parents), so it didn't come in with another change; and it is dated 10 seconds or more before the head was first named by a push.
     Then the branch had that commit already whenever anyone looked, so every diff they were shown was measured from it, and a merge from that base does what such a diff says.

  Else it leaves, and is told what to do: merge the branch in, or push an empty commit where there is nothing to merge, after which its diff says it all; or, where the record has a gap, open another pull request.
  *Also one closed and opened again as it was,* for good (AAE's t-4899). Until 2026-12-28 it kept the approvals from before, for AAE closed and opened one to have its check run again, and it took more to tell whose those were than all the rest. AAE has it run again otherwise now (`assigned`, in `pr.yml`), and of 269 merges in two days
  nothing else had closed one.
  *Why a date:* the forge's merge commit holds nothing secret, so whoever guesses its second can make the same one beforehand and take that in; but it carries that second. *Why 10 s:* the forge had each of 829 merges
  on the branch within 5 s of its date, and of 1,000 honest pull requests the quickest came 12 s after the merge that it had taken in. A minute would have sent 29 of them back.
  *Asked of the branch, not of the trial,* whose first parent is a merge of the queue's own that the branch never gets: by the time one is let go, all those ahead are in the branch as the forge merged them.
  *What it costs:* of the last 700 merges in AAE and 299 in the homelab, 24 would have been sent back for 2, most of them built on another pull request that went in first, and 2 that AAE had closed and opened to run a check again. *Why not merge from the older base and compare,* to let those through:
  it conflicts, or comes out otherwise, for most of them. AAE's boundary asks the same before one joins, so few spend a check on it.
  *What it rests on:* what is on the branch's line was put there by the forge, as it merged. A fast-forward or a rebase asked for by a person puts commits there with the dates that their author wrote. The forge's times are whole seconds: what falls in the very second of an approval isn't told from what came before it.

- **D14 One that waits for an approval of its newest commit is told so** (Bruce, 2026-12-29, AAE's #2062). They had its branch
  updated from the forge's page while it was in the queue, so it left, and asked for its merge again. The forge went on showing their
  approval, though it was of the commit before, its page waited for `merge-queue`, and the queue left it out with no word. Now:
  - one that leaves because its branch moved has the status `pending` on its new commit, which says what lets it in again: an
    approval, and its merge asked for anew (the forge keeps the old request, which is to be cancelled first, D8);
  - one whose merge has been asked for longer than a minute (`unapprovedWait`: many ask first and approve next), with an approval of
    only an older commit, gets a comment that says which commit needs one, and the status `pending`, once for each commit and
    asking. The approval alone then lets it join.

  Not where the newest commit was approved and that was taken back, nor where the approver has asked for changes since; and one
  that no approver ever approved is left alone, as the forge's page says that itself. `pending`, not `failure`: nothing failed, and AAE
  tells an agent of a `failure` as of one that was thrown out.

## Forge facts it rests on (Forgejo 15.0.13 and 15.0.14, tried on a throwaway copy)

- With `merge-queue` required, `apply_to_admins` and push off: a merging account's merge is
  refused (405, "Not all required status checks successful"); Bruce's (repository owner, forge
  administrator) plain merge is refused; his `force_merge` goes through (D3); his push is
  refused, by the API (403) and by git ("pre-receive hook declined").
- "Merge when checks succeed" (`merge_when_checks_succeed`) is accepted while the status is
  missing (201), and `DELETE .../pulls/N/merge` cancels it (204), for whoever asked and for
  anyone who may merge into the branch (its merge whitelist), else 403. Asked while one is
  scheduled, by anyone: 409, "already scheduled to auto merge when checks succeed". Once `merge-queue` is set to
  `success`, the forge merges within seconds, as whoever asked.
- Forgejo 15 has no call for a run's jobs or a job's log (404; D9). A `pull_request_target` run's
  `commit_sha` in `GET /actions/runs` is the pull request's head: for a check pull request, the
  trial.
- Each push to a pull request, its opening too, is a `pull_push` in the timeline, whose `body` is JSON with `commit_ids`, the newest last (of a forced one, what was and what is). Of the last 999 merges, the last push named the merged commit so in each. A push while it is closed is none, nor is what the forge takes up as it is opened again.
- The API's `head.sha` is the head branch's newest commit, read there; `refs/pull/N/head` is the forge's copy, which it renews as it works through a push, for the pull requests that are open then. So a commit pushed while one is closed is its head once it is open again, and the copy stays at the one before until the next push, or until the forge takes it up as it is closed and opened once more. A copy that fails (`PushToBaseRepo`) is logged and not tried again, and no `pull_push` is noted. An approval of the new commit, which needs that commit in the repository (another pull request has it), is stale at once where its diff differs from the copy's, and counts where it doesn't: an empty commit, or the branch merged in.
- Each review is a `review` there as it is sent, with its `review_id`; one written as a draft has another from when it was begun (all 570 of 192 pull requests looked at had theirs). A dismissal by hand or by a push is a `dismiss_review`; one by its giver's next review isn't noted.
- A pull request's reviews come by pages of 50, from which the forge then leaves out other people's
  unsent drafts: a short page isn't the last, so they are read until a page is empty.
- The timeline needs a token with `read:issue`. It is read whole, with no page asked for. Asked
  for by pages, its end can't be told: the forge takes a page of 50 and then leaves out inline
  review comments and references from repositories the account can't read, so a page in the
  middle can be short, or empty, and its `X-Total-Count` counts only the page.

## Rights

The queue's account: write on each repository it queues (the least that sets a status; it
merges nothing itself, and is not among those who may). Its token: `write:repository` and
`write:issue` (comments, telling Bruce). The tests run it with those rights.

The trials account: read on each repository, and its own fork of each (Actions off), where it
pushes trial branches and from which it opens the check pull requests. Its token:
`write:repository` (its fork's branches, and pull requests).
