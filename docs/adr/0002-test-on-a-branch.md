# 2. Test the merge commit on a branch with GitHub Actions

Date: 2026-12-25. Status: accepted when this file is merged.

## Decision

Keep the way to merge from `docs/design/merge-queue.md`: GitHub merges on a temporary branch, Pit makes its own commit out of the result, the project's workflows run on the branch `pit/<number>-<random>`, and `main` moves to this commit. The test on `pit-spike` changed two details:

1. **A refusal of the landing is not always final.** Pit reads `main` and tries again a few times before it pauses. This corrects point 1 of `docs/adr/0001-landing.md`.
2. **A pull request that changes a workflow can enter the queue**, with `/pit ack` like every protected file. The plan refused it until this test.

## Setup

- Repository [`pit-spike`](https://github.com/CrisH2307/pit-spike), public, with the two rulesets of `docs/adr/0001-landing.md`. Its workflow runs on every push.
- App permissions: checks, contents, issues and pull requests (read and write), metadata (read).
- Program: [`spike/queue/main.go`](https://github.com/CrisH2307/Pit/blob/20cc2aa/spike/queue/main.go), run once on 2026-12-25. It is not merged.

## Results

| Check | What happened | Result |
|---|---|---|
| 1a. The workflow starts on `pit/...` | One run. It appeared after 7 seconds and ended after 13 to 17 seconds. Its fields: `path=.github/workflows/on-push.yml`, `event=push`, `head_branch=pit/12-a`, `run_attempt=1` | Pass |
| 1b. The temporary branch starts nothing | No run for its two commits. Their messages have `[skip ci]` | Pass |
| 1c. The commit lands | `PATCH git/refs/heads/main` with `force=false` gave 200 | Pass |
| 1d. GitHub shows the pull request as merged | Yes. The author of the merge commit is the App | Pass |
| 2. Delete the branch and create it again for the same commit | A second run started. Both have attempt 1 | Recorded |
| 3. A text conflict | `POST merges` gave 409 | Pass |
| 4. A lost answer, then the same request again | Pit's side closed the connection after 150 ms. `main` had not moved. The second request gave 422, "Reference cannot be updated". The third one gave 200 | **Different from the plan** |
| 5. A pull request that changes a workflow | The merge, the branch, the run and the landing all worked, although the App has no permission for workflows | Recorded |
| 6. The merge button without an exception for admins | 405, "Repository rule violations found". `main` did not move | Pass |
| 7. The same merge by an admin, after the ruleset got the exception "admins, for pull requests only" | 200, the pull request is merged. A direct push by the same admin was refused, "Cannot update this protected ref" | Pass |

## What this means for the code

1. After any refusal or lost answer, Pit reads `main` first. If `main` has not moved, it waits a few seconds and sends the same request again, at most five times. Only then does it pause the queue. We think that GitHub was still working on the first request in check 4, but nothing in its answer proves that.
2. Pit looks for runs by the name of the branch and the commit, not by the commit alone. After a landing, the same commit runs again on `main`.
3. Pit counts all runs of the branch. A second run of the same commit can fail while the first one passed.
4. The App could read the runs without the permission `actions: read`. The likely reason is that the repository is public. Pit still asks for the permission, because a private repository needs it.

## The first run of the real queue

On 2026-12-25, Pit itself ran on `pit-spike` with the code of commit `5fe17f4`. No case gave an error in its log.

| Case | What happened |
|---|---|
| Normal way | The branch, one run, and `main` moved to exactly the tested commit, 91 seconds after the command |
| A failing workflow | It needed `/pit ack`, because it changed the workflow. The test failed, and the pull request left the queue with a link to the run. The queue was not paused |
| Two pull requests change the same line | The first one landed. The second one left the queue because of the conflict |
| `kill -9` while the workflow waits to start | After the next start, Pit found the finished run in 2 seconds. There was one test and one landing |
| An admin merges with the API | The comment says that Pit did not test it. The next pull request landed normally |
| `main` moves during a test | Pit dropped the test, made a new commit and landed that |

One thing was wrong: Pit read two commands in the same round, and the second one went first. Now the time of the command on GitHub decides, and Pit starts no test while an earlier command did not run yet.

Not tried there: `hold`, `resume`, `repair`, a broken `main`, a private repository, and a kill during the landing itself.

## Not tested

- A click on the merge button in a browser. Checks 6 and 7 used the API request for the same merge.
- A person who may push but is not an admin, after the ruleset got the exception.
- A new workflow file, or a workflow change that comes from a fork. Check 5 added one comment line to an existing file, on a branch of the same repository.
- Private repositories and repositories of an organization.
- A commit that waits longer than a few seconds for its first run. The limit of 5 minutes is a guess.
