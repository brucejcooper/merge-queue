# CLAUDE.md

For anyone, person or agent, who works on this repository.

- What it is for: `docs/requirements.md`. How it is built and why: `docs/design.md`. Change them
  in the same pull request as a change that alters them.
- Keep it small: no dependencies beyond Go's standard library and git.
- Check a change: `go vet ./...` and, against a throwaway Forgejo of the same version as the real
  one, `MQ_FORGE_JSON=<its file> go test ./internal/queue -count=1` (the README says what the file
  holds). Without it the queue's tests skip, and nothing has been shown. Say in the pull request
  which you ran and what it printed. `nix build` builds the package the homelab runs.
- A change to how the queue merges is a change to what main's protection rests on: say in the
  pull request what it does to the cases in `internal/queue/forge_test.go`, and add one for a new case.
