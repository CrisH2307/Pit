# Day 1: landing test and project skeleton

Status: waiting for approval. Covers the day 1 row of section 14 in `SPEC.md`. No product feature is built on day 1.

## Goal

1. Find out if a GitHub App can move a protected `main` to an exact commit in a repository owned by a personal account. All of v0.2 depends on this.
2. Create the smallest project that builds, tests and runs CI, so that day 2 can start with the database.

## What needs approval

| # | Item | Why |
|---|---|---|
| 1 | A public throwaway repository, `pit-spike` | Rulesets are free only on public repositories. The test must not touch a real one |
| 2 | A test GitHub App, `pit-spike-<random>`, installed only on that repository. Permissions: contents and pull requests (read and write), metadata (read) | The App is what must pass the test. Creating and installing it needs a person in the browser |
| 3 | One dependency: `github.com/jackc/pgx/v5` | The Postgres driver. Go has none built in. It is added on day 2, when code first needs it |
| 4 | CI on pull requests into `qa` and `main`, and on pushes to `qa` | The rules ask before any new CI trigger |
| 5 | MIT license, with "The Pit authors" as the holder | Without a license, friends have no clear permission to use the code |

**No other dependency for v0.1 is planned.** The GitHub calls, the App login token and the AI calls use the Go standard library, because Pit needs only a few endpoints. If that becomes a lot of code, a new request comes first.

## Part 1: landing test

A small Go program runs the test on the owner's computer. The App's private key stays there, outside every repository. The owner's own GitHub login creates the repository and the rulesets.

The App has no administration or workflows permission and no webhook.

**Setup order:** push the first commit, which contains a workflow that runs on every push. Cut the PR branches from it, open the PRs, install the App, then turn on the rulesets.

**Rulesets on `main`:**

- `restrict-updates`: only the App can bypass it.
- `no-force-push`: blocks force pushes and deletion. Nobody can bypass it.

| Check | Steps | Passes when |
|---|---|---|
| 0. The protection is real | The owner pushes one new commit on top of `main` | GitHub rejects it because of `restrict-updates` |
| 1. The App can land | The App builds a merge commit for PR 1 and updates `main` to it with `force=false` | `main` is exactly that SHA |
| 2. Old candidates fail | Build candidates for PR 2 and PR 3 on the same base. Land PR 2, then try PR 3 | GitHub answers that it is not a fast-forward, and `main` does not move. This proves the API and the ruleset together |
| 3. PRs show as merged | Read PR 1 and PR 2 every few seconds for up to 2 minutes | GitHub reports both as merged. The time is recorded |
| 4. PR with newer commits | Build a candidate for PR 4, push one more commit to PR 4, then land the candidate and wait 2 minutes | Recorded only. The spec expects the PR to stay open (`partly_landed`) |
| 5. Candidates do not start Actions | The App pushes one new commit, which contains the workflow, to a normal branch. Then it pushes the same commit to a candidate ref that does not exist yet, and reads the ref back | The branch starts a run. No run names the candidate ref within 2 minutes |
| 6. The App cannot rewrite `main` | The App updates `main` to an older commit with `force=true`. Then it lands one more normal candidate | GitHub names the force push rule, `main` does not move, and the normal landing works |

Check 0, the branch push in check 5 and the last landing in check 6 are controls. Without them, a wrong setup could look like a pass. A rejection for any other reason, such as an expired token, is not a pass.

**If a check fails**

| Check | Next step |
|---|---|
| 0 or 6 | Fix the rulesets and run all checks again |
| 1 | Stop and ask the owner: test again in a free organization, or redesign landing |
| 2 | Stop. Landing is not safe with this API, so redesign it |
| 3 | Pit closes the PR itself with a comment that links the landed commit |
| 5 | Use a branch and tell users to exclude it from their workflows |

v0.1 continues in every case, because it never updates a branch.

**Result:** `docs/adr/0001-landing.md` records each request, GitHub's answer and the decision. It also lists what was not tested, such as landing a PR that edits a workflow file. The test program is not merged. The throwaway repository and the App are deleted only after the owner agrees.

## Part 2: project skeleton

```
go.mod                       module github.com/CrisH2307/Pit
engine/cmd/engine/main.go    starts, reads its settings, stops cleanly
engine/cmd/engine/main_test.go
compose.yml                  Postgres for development, reachable only from this computer
.github/workflows/ci.yml
LICENSE
README.md                    what Pit will do, its status, how to build it
AGENTS.md                    updated: the real commands, and that CI exists
```

Other folders from section 11 of the spec appear when they have code. Empty packages would only add noise.

**CI has one job, `check`:** formatting (`gofmt`), `go vet`, build, and `go test -race`. It has read-only permission, no secrets, and every action is pinned to a full commit SHA. The Postgres service is added on day 2 with the first database test. `go vet` is enough linting for now, and a larger linter would be a separate request.

`AGENTS.md` gets the exact build and test commands and names `check` as the required job. This is a rule in the text. No GitHub setting changes on this repository.

## Pull requests

1. `[DEV REVIEW]` Landing result: `docs/adr/0001-landing.md`, and changes to `SPEC.md` if a check fails.
2. Skeleton, CI, license and `AGENTS.md`.

This note has its own PR before both. No acceptance criterion is finished on day 1. The landing test prepares AC4 to AC6 and AC37. The two PRs share no files, so they can be reviewed in any order.

## Not on day 1

Database schema, polling, comments, AI calls, the demo app and the setup guide for friends.
