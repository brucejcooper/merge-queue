# CLAUDE.md

For anyone, person or agent, who works on this repository.

- What it is for: `docs/requirements.md`. How it is built and why: `docs/design.md`. Change them
  in the same pull request as a change that alters them.
- Keep it small: no dependencies beyond Go's standard library and git.
- Check a change: `tests/check.sh` (what pr.yml runs on every pull request): `go vet ./...`, every
  test, the queue's against a throwaway Forgejo of the same release as the real one (`tests/forge.sh`
  starts it, made-up accounts), none of them skipped, and `nix build`, the package the homelab runs.
  Here, with 2 GB or so, `GOMAXPROCS=2`; `FORGEJO_BIN` names a Forgejo binary already fetched. A test
  that skips fails the check: a queue test without a forge shows nothing. Say in the pull request
  what it printed.
- A change to how the queue merges is a change to what main's protection rests on: say in the
  pull request what it does to the cases in `internal/queue/forge_test.go`, and add one for a new case.
