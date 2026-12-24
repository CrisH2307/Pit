# 1. Land by moving `main` to the tested commit

Date: 2026-12-24. Status: accepted when this file is merged.

## Decision

Keep the landing design in section 3.3 of `SPEC.md`. Pit builds a merge commit, tests it, and then moves `main` to that exact commit with `force=false`. Two rulesets protect `main`. v0.2 can build on this.

## Why we tested it

GitHub's documentation allows an App to bypass a ruleset, but it does not mention repositories owned by a personal account. If the App could not move a protected `main`, or could move it to an old candidate, the merge queue would need another design.

## Setup

- Repository: [`pit-spike`](https://github.com/CrisH2307/pit-spike), public, owned by a personal account, with a workflow that runs on every push.
- App permissions: contents and pull requests (read and write), metadata (read). Installed only on that repository.
- Ruleset `restrict-updates` on `main`: only the App can bypass it.
- Ruleset `no-force-push` on `main`: blocks force pushes and deletion. Nobody can bypass it.
- Program: [`spike/landing/main.go`](https://github.com/CrisH2307/Pit/blob/65ef3fc2dc2af8f1f2cf8401f4499e7e4127b063/spike/landing/main.go), run once on 2026-12-24 (UTC). It is not merged.

## Results

| Check | Request | GitHub's answer | Result |
|---|---|---|---|
| 0. The protection is real | The owner pushes a new commit to `main` with git | `GH013`, "Cannot update this protected ref" | Pass |
| 1. The App can land | `PATCH git/refs/heads/main`, `force=false`, candidate of PR 1 | 200, and `main` is the candidate | Pass |
| 2. Old candidates fail | The same request with a candidate built before PR 2 landed | 422, "Update is not a fast forward". `main` did not move | Pass |
| 3. PRs show as merged | `GET pulls/1` and `pulls/2` after landing | `merged=true`, first seen after 6 and 5 seconds | Pass |
| 4. PR with a newer commit | Land the older tested head of PR 4 | 200. Two minutes later the PR is still open and not merged | Recorded |
| 5. Candidates do not start Actions | `POST git/refs` with the same commit, first as a branch, then as `refs/pit/candidate/<id>` | 201 for both. The branch started one run. The candidate started none within 2 minutes | Pass |
| 6. The App cannot rewrite `main` | `PATCH git/refs/heads/main`, `force=true`, older commit | 422, "Cannot force-push to this branch". A normal landing still worked afterwards | Pass |

## What this means for the code

1. Treat 422 "Update is not a fast forward" as "`main` moved": build a new candidate. Do not depend on the text alone. Read `main` again to decide.
2. A PR can take several seconds to show as merged. Poll before marking it `partly_landed`.
3. The `partly_landed` state is needed, because GitHub really leaves such a PR open.
4. If the commit has no author, GitHub writes the App as the author. v0.2 must decide which author a merge commit shows.

## Not tested

- A PR that changes a file in `.github/workflows`. The App has no workflows permission, so GitHub may refuse the candidate or the landing. Test this before v0.2.
- PRs from forks, and repositories owned by an organization.
- Two landings at the same moment, and rate limits.
- Whether a candidate ref starts Actions later than 2 minutes after the push.
