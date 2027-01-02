# merge-queue

A merge queue for Forgejo: each pull request is checked as the branch will be when its turn
comes (the branch, those ahead of it, itself), two at once, and merged by itself, in order, by
its own merge commit. The forge enforces it: the branch's protection requires the queue's status.

- What it is for: [docs/requirements.md](docs/requirements.md)
- How it works and why: [docs/design.md](docs/design.md)

## Joining

Ask for the merge on the forge: **Merge when checks succeed** (`merge_when_checks_succeed`), once
the pull request is approved. Anyone who may merge does it this way: a person, Renovate, AAE's
boundary. The ask is for the commit it was made for: after a push, or once it has left the queue,
cancel the old one there and ask again (the forge keeps it, but the queue doesn't count it).
The queue's page says where it is, and so does the pull request's `merge-queue` status.

## Running it

    merge-queue -config /etc/merge-queue/config.json

```json
{
  "forge": "https://git.8bitcloud.com",
  "token_file": "/var/lib/merge-queue/token",
  "account": "merge-queue",
  "trials_account": "merge-queue-trials",
  "trials_token_file": "/var/lib/merge-queue/trials-token",
  "listen": "0.0.0.0:8470",
  "state": "/var/lib/merge-queue/state",
  "cache": "/var/cache/merge-queue",
  "page": "http://forgejo:8470/",
  "queues": [
    {"repo": "bruce/AutonomousAgenticEngineering", "checks": ["pr / check (pull_request_target)"],
     "approvers": ["aae-review", "bruce"], "approvals": 1, "at_once": 2, "tell": "bruce"}
  ]
}
```

A queue's `checks_if_changed` names checks that only some pull requests need (design.md D11), such as
`[{"check": "vm / test (pull_request_target)", "paths": ["machine", "flake.lock"], "timeout": "3h"}]`: one that changes something
at one of those paths, files or directories from the top, must pass that check too, within its `timeout` if it has one (else the queue's). The check's workflow starts
by the same paths (`on.pull_request_target.paths`).

A key the program doesn't know is refused at its start: a misspelt one would be a rule that nobody keeps.
So is a queue with no `checks`, with `approvals` left out or under 1, or with fewer `approvers` than `approvals`.

A queue's `approval_if_changed` names what only one person lets in (design.md D12), such as
`[{"by": "bruce", "paths": ["keys", "deploy/hosts.nix"]}]`: one that changes something there, as it merges, needs their own
approval besides the usual ones, or it leaves the queue: of its newest commit, or of an earlier one that did just the same there.

A queue's `block_on_rejected_reviews: true` says that its branch's protection has that set, which the
queue's account can't read: any request for changes the forge still counts then keeps a pull request
out, of an older commit too (design.md D10). Leave it out where the protection doesn't block.

The NixOS module (`nixosModules.default`, `services.merge-queue`) writes it and runs the
service. `account` has write on each repository (it sets the status); `trials_account` only
reads, and its fork holds the trials and their check pull requests (design.md D7). The
repository's own check must run on pull requests from that fork.

`logs` (`services.merge-queue.logs`) says where a failed check's log is asked, with the queue's
token: a forge of Forgejo 16 or later has the calls itself (leave it out); on 15, name whatever
serves them (design.md D9).

## The override

When the queue itself is broken, one named pull request may go in without its check:

    MERGE_QUEUE_TOKEN=<your token> merge-queue override -repo owner/name -pr N -reason "why"

It writes the reason on the pull request, then sets the status, and says there if the forge didn't take it
(a forge may take it from an administrator alone: ours does, design.md D3). The rule is never lifted.

## Tests

    tests/check.sh

What pr.yml runs on every pull request: `go vet`, every test, and `nix build`.
`internal/queue/forge_test.go` runs the queue against a real Forgejo of the real forge's release
with made-up accounts, which `tests/forge.sh DIR` starts (fetching the release once, its checksum
checked) and describes in `DIR/forge.json`: by hand, `MQ_FORGE_JSON=DIR/forge.json go test
./internal/queue`. Without it they skip, and the check fails on a skipped test.
