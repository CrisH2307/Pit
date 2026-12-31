# Rules for coding agents in this repo

Pit is a GitHub App and merge queue that checks pull requests against approved requirements. `SPEC.md` is the source of truth. Full team rules: the `team-workflow` skill.

- Every PR targets `qa`, one branch (`NEEDS_CRIS_REVIEW/<topic>`) and one PR per task, cut from `origin/qa` in your
  own worktree. Only the release PR targets `main`, and only Cris merges it.
- Never merge, never push to `qa` or `main`, never force-push. Merges into `qa` need Cris's yes in words.
- Small commits, authored and committed as `Cris Huynh <119613966+CrisH2307@users.noreply.github.com>`. No AI
  author, no Co-Authored-By, no footer.
- No em dashes or en dashes anywhere. Short, plain sentences.
- No secrets. No new dependency, permission, secret, CI trigger or unpinned action without asking first.
- PR title `NEEDS_CRIS_REVIEW | <plain sentence> (#issue)`; body = `.github/pull_request_template.md`.
- Ready = every required CI job green on the first run, plus two reviews at the head commit. The
  required job is `check` in `.github/workflows/ci.yml`.
- Safety paths (need `[DEV REVIEW]` and an independent review): landing, the runner, job leases and
  fencing tokens, migrations, command permissions, and the rule that AI output never approves a merge.
- Every PR names the AC numbers from section 12 of `SPEC.md` that it covers. Write the acceptance test first.
- The inverted index, queue ordering and failure search are written by the owner. Agents may add interfaces and tests for
  them, never the implementation.
- When your context passes 50%, write a hand-over note and move to a fresh session.

## Build and test

Run these from the repository root. CI runs the same commands. The database tests need `PIT_TEST_DATABASE_URL`,
see `docs/develop.md`. Without it they are skipped, so set it before you say that the tests pass.

```
test -z "$(gofmt -l .)"
go vet ./...
go build -o bin/ ./...
go test -race ./...
```
