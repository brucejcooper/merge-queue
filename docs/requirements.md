# The merge queue: what it is for

Bruce, 2026-12-20: "PRs aren't checked at approval, they should be checked at merge time,
pipelined through a merge queue", and the rule holds for everyone: "yes, fucking everyone.
only exceptions allowed through." Batches (AAE's AD-50) went: a pull request that went in
inside a batch could not be traced to its own merge.

## Requirements

- **REQ-1 One queue for each protected branch.** A pull request joins at the end when it is
  approved and someone with the right to merge asks for it: "Merge when checks succeed" on the
  forge. That is how a person, Renovate and AAE's boundary all join; the queue reads the forge,
  not anybody's tasks. Nothing is checked before it is in the queue. An ask is for the commit it
  was made for, into the branch it was made for: after a push, its merge must be asked for again,
  because whoever let the one before go hasn't seen the new one. One whose merge is asked for and that only lacks an approval of
  its newest commit is told so on it.
- **REQ-12 A request for changes isn't lost, nor in the way for ever.** One of the newest commit, or
  given after that commit was approved, keeps the pull request out, until it is merged. One from before
  the newest commit was approved doesn't. (Bruce, 2026-12-24, asked who decides
  that what they wanted changed was done: "The reviewer and the judge do".) No check is spent on one that the
  forge wouldn't merge, and whose request holds it is said on the pull request.
- **REQ-2 Checked as it will merge.** Each is checked as the branch will be when its turn
  comes: the branch, those ahead of it in the queue, and itself. Pipelined: the next one's check
  starts without waiting for the one ahead to finish, as many at once as the runner has slots
  for checks (two now).
- **REQ-13 A check only some need.** A repository can name a check that a pull request must pass only
  if its own change is at one of the paths named with it: one that is too long, or needs too rare a machine, for every
  merge. Such a pull request doesn't merge without it, also when that check never starts. The others don't need it.
  Those behind such a one wait for it as for any other ahead of them (REQ-3), and no longer. (AAE's t-4132: the whole secrets machine tried in a VM, 20 minutes on the one machine that can.)
- **REQ-14 What only one person lets in.** A repository can name paths, and whose approval a change there needs besides the usual one.
  A pull request that changes one of them as it merges goes in only with that person's own approval, standing until it is merged: of its newest commit, or of an earlier one that did just the same to those files, by git's hashes, as the person was shown it.
  So their yes holds however often the branch is merged in, and whatever else the pull request changes since, and no longer than what they said it to. (AAE's t-3929: one came to its person four times with the same change of them.) What counts is the merge that is made: also when
  its own changes don't show it, because the branch, or one ahead of it, has moved a file there meanwhile. One that leaves them alone needs nothing more, however often they
  change on the branch. (AAE's t-4443: 22 of 23 merges that AAE sent back for such a file had never touched it, since it could only guess at the merge.)
- **REQ-15 What merges is what was shown.** A pull request goes in only where its merge does what its diff showed those who approved it, and only where
  the forge's record says which diff that was. One whose branch holds an older state of a change that went in meanwhile, with nothing of that in its diff, would undo the other with no
  conflict and its approval standing: it leaves, and is told to merge the branch in, so that its diff says it. (AAE's t-4757.)
- **REQ-3 Merged by itself, in order.** When the one at the front has passed, that pull
  request is merged, by its own merge commit, and the forge shows it merged. Then the next.
  Never one before those ahead of it, and nothing is ever merged that stands for several.
- **REQ-4 One that fails leaves alone.** A failed check or a conflict takes that one out,
  back to whoever asked, with the output, on the pull request itself; where the output can't be
  had, why not is said there instead. A call that the forge doesn't take is made again until it is said. Those behind it were
  checked with it in, so they are checked again without it. A failure or a conflict counts
  against a pull request only once everything it was checked on is known to be good: it is at
  the front, or all those ahead of it have passed. Until then it keeps its place, and the page
  and its status say so.
- **REQ-5 The merged tree is the checked tree.** After each merge the branch's tree is
  compared with the tree that was checked. The same: nothing is checked again. Not the same
  (somebody merged by hand), or the branch moved by anything else: the queue's checks start
  again on the branch as it is. So two that pass apart can't break the branch together.
- **REQ-6 The forge enforces it.** The branch's protection requires the queue's own status,
  `merge-queue`, which the queue sets on a pull request's own head only when it is at the
  front and passed. Nobody pushes to the branch, administrators included; the merge button
  refuses everybody until then.
- **REQ-7 It can't get stuck.** A check that doesn't report in time is run once more, then
  treated as failed and said. One that can't be tried, since the forge never took its newest commit
  in, leaves within minutes and is told what to do: it doesn't hold up those behind it. The queue is kept on disk and goes on after a restart. It works
  while AAE is down: it is a service of its own.
- **REQ-8 It can be seen.** A page shows each queue in order, and what each in it is doing,
  and the last that left it, with why.
- **REQ-9 The check's rights don't grow.** What a check runs is pull-request code that nobody
  but a reviewer may have read: it runs as a pull request's check runs today (the repository's
  own pull-request workflow, main's copy of it, in a runner slot that reaches only the internet and the
  forge, with a token that only reads and no identity to ask for more with). A pull request that changes the workflow counts only from main's copy.
- **REQ-10 Exceptions are deliberate and seen.** The only way round is an override: for one
  named pull request, with a reason, by whoever may give it, logged on the pull request where
  Bruce sees it. A change to the branch's protection, or a commit on the branch the queue didn't
  let in, by anyone, is noticed and told to Bruce, each time, however often it happened before and also when
  the forge doesn't take the first call. (What a writer can read of the protection the
  queue watches; whom it applies to and who may push, the owner's reconcile keeps: design.md step 8.)
- **REQ-11 It is checked itself.** Every pull request to this repository is checked before it
  merges (pr.yml, `tests/check.sh`): the queue's cases against a real Forgejo of the real forge's
  release, none skipped, and the package the homelab runs. Main requires that check, once it is
  seen to run (the homelab's `aae-dev.nix`, `merge.checks`). A fault here would stop every merge
  it gates. Each check fetches the Forgejo release from codeberg (the runner's slots keep no cache):
  while codeberg is down, checks here fail, and nothing merges unchecked.
