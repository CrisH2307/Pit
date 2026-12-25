# 1. Land by moving `main` to the tested commit

Date: 2026-12-24. Status: accepted when this file is merged.

## Decision

Keep the landing design in section 3.3 of `SPEC.md`. Pit builds a merge commit, tests it, and then moves `main` to that exact commit with `force=false`. Two rulesets protect `main`. The tests listed at the end are still needed before v0.2 ships.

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

1. After any refusal or lost answer, read `main` before doing anything else:
   - `main` is the candidate, or already contains it: finish the landing.
   - `main` moved forward from the candidate's base: build a new candidate.
   - `main` no longer contains that base: pause the queue and ask a maintainer, as section 3.3 says.
   - `main` did not move after a refusal: wait a few seconds and retry the same SHA, at most five times. Then pause and report, because a rule or a permission refuses the update. `docs/adr/0002-test-on-a-branch.md` says why one refusal is not enough.
   - `main` did not move after a lost answer: retry the same SHA.
2. Merged PRs were seen as merged within 6 seconds. Mark a PR `partly_landed` only if it is still open and its head differs from the tested head. If the head is the same, keep polling for a limited time, then report an error.
3. The `partly_landed` state is needed. GitHub left such a PR open for the 2 minutes we watched. This was one test, with an empty newer commit pushed before the landing.
4. If the commit has no author, GitHub writes the App as the author. v0.2 must decide which author a merge commit shows.

## Not tested

Before v0.2:

- A real `git merge --no-ff`, pushed with git to `refs/pit/candidate/<id>` and then landed. This test built its commits and its candidate ref through the API.
- A PR that changes a file in `.github/workflows`. The App has no workflows permission, so GitHub may refuse the candidate or the landing.
- A crash or lost answer during landing, followed by a retry of the same SHA.
- The owner using the Merge button. Check 0 tried only `git push`.
- PRs from forks.

Before v0.4: one update that lands several PRs.

Also not tested: repositories owned by an organization, deleting `main`, two landings at the same moment, rate limits, and Actions runs that start more than 2 minutes after the push.
