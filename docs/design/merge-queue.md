# The merge queue (v0.3)

Status: approved on 2026-12-25 with the recommended choices A, B and C. This is points 3 and 4 of `docs/design/second-review.md`. Better warnings (v0.2) come first, so nothing here blocks them.

## Goal

Two pull requests pass their tests alone, but break `main` together. With the queue, an approver writes `/pit queue` on a pull request. Pit merges it with the current `main` on a separate branch, the project's own GitHub Actions test exactly this commit, and Pit moves `main` to it only if they pass.

```
/pit queue -> conditions -> merge commit on branch pit/7-k3m9qa -> GitHub Actions
   pass -> check everything again -> main moves to this commit
   fail -> out of the queue, with a link to the run
```

A project turns the queue on by naming its workflows in the policy file. Without this, Pit only warns, as today, and needs no new permission.

```json
"queue": {"workflows": ["ci.yml"], "timeout_minutes": 60, "protected_files": ["package.json"]}
```

## Your choices

| # | Choice | My recommendation | Why, and what it costs |
|---|---|---|---|
| A | May an admin still merge with GitHub's button in an emergency? | Yes. The rule for `main` lets admins pass "for pull requests only" | Pit runs on somebody's laptop. If only Pit can merge and the laptop is off, nobody can ship. The cost: such a merge was not tested by Pit. Pit sees it, names it in the comment, and tests the next one on top of it |
| B | Which changed files need an extra yes (`/pit ack`)? | `.github/` always, and the files that the project lists | These files decide what the tests are, so a change could make them weaker without anybody seeing it. Pit can land a change of a workflow (see the test below). The approved plan also said dependencies. I would not hold these by default, because then every update of a package needs a person. A project can add them to the list |
| C | Can a pull request without a requirement enter the queue? | Yes, but only with `/pit ack` | The spec blocks it. Then somebody who fixes a typo must first write an issue and approve it. People would turn the queue off |

One new GitHub permission: read the runs of GitHub Actions (`actions: read`). The queue also needs the permission to write code, as planned from the start. No new dependency and no new secret.

**One thing to know before you say yes.** With the queue, the private key of the App can change `main`, because the App may pass the rule that protects it. Today a stolen key can only write comments. The guide must say this clearly.

## Entering the queue

`/pit queue <code>` works only for approvers. The comment shows the command. The code is new since the approval of this plan: without it, an author could push a commit in the moment between the look of the approver and the command. It is the approval to merge **this commit**, and Pit does not look at GitHub's own reviews. After a new commit, another target branch, another `Requirement:` line or a changed text of a requirement, the pull request leaves the queue and needs a new command. Otherwise the author could add code after the approval.

Pit refuses the command, and lists everything that is missing at once, if:

- the pull request is closed, a draft, comes from a fork, or goes to another branch than the target branch
- a linked requirement is not approved, or its text changed after the approval
- a requirement is retired, or its issue is closed. Pit does not compare closed issues
- a warning about one of its requirements is open

A pull request can also be in the queue already when a comparison starts. The others then go first.

Pit finds a text conflict with `main` only when it makes the merge commit, because GitHub does not always know it earlier. The pull request then leaves the queue.

These need `/pit ack <code> <reason>`, which also queues the pull request:

- it has no requirement (choice C)
- a comparison was not possible, or a part of the AI's answer was not usable. While a comparison still runs, Pit waits for it
- it changes a protected file (choice B). A file that moved away counts too, and so does a list of files that is too long for GitHub to give completely
- the tests of this commit failed before, or passed only at a second try

The code works like the one for approvals: it stands for exactly the list that Pit showed, for this commit. A new commit or a new entry in the list makes a new code. Otherwise somebody could accept something that they never saw.

`/pit hold <reason>` takes a pull request out of the queue. `/pit resume` starts a queue again that Pit paused.

## Testing

1. GitHub merges the two on a temporary branch `pit-tmp/<random>`, with its ["merge a branch"](https://docs.github.com/en/rest/branches/branches#merge-a-branch) request. This branch starts from a copy of `main`, and its commits say `[skip ci]`, so that no tests start here. A conflict ends the attempt.
2. Pit makes the real merge commit: the files of this result, and the current `main` and the approved commit as its two parents. The App is its author, as with other bots. The message has only the numbers of the pull request and its requirements, because a title could contain `[skip ci]` too. Pit deletes the temporary branch.
3. Pit creates the branch `pit/<number>-<random>`. This starts the project's workflows.
4. Every 15 seconds, Pit reads the runs of this commit. For each workflow in the policy file, there must be at least one run of this file, started by a push, on this branch, for this commit. **All** these runs must be finished with `success` at their first attempt. One good run does not hide a failed one.

So Pit needs no Git, no copy of the code, and never runs the code of a pull request.

GitHub also makes a test merge for each pull request, but Pit cannot use it. Since [February 2026](https://github.blog/changelog/2026-02-19-changes-to-test-merge-commit-generation-for-pull-requests/), GitHub does not always renew it when `main` moves.

| What Pit sees | Result |
|---|---|
| Every run passed at its first attempt | Pass |
| One failed | `fail`. The pull request leaves the queue. The comment links the run |
| Passed only after somebody started it again | `flaky`. It leaves the queue |
| Cancelled, or GitHub had a problem | `error`. Pit tries once more with a new commit. Then it leaves the queue, and nobody is blamed |
| No run after 5 minutes | `error`. The comment says to add `pit/**` to the branches of the workflow |
| Not finished in time | `error`, with the time limit |

The spec also repeats a failed test once. Here, Pit does not, because a repeated run costs minutes and a flaky test cannot land in any case. If the same content comes back after a failure, it needs `ack`.

If tests fail, Pit looks at the finished runs for exactly the current commit of `main`. If one of them failed, `main` is broken: Pit pauses the queue and does not blame the pull request. If there is none, the comment says that nobody knows if `main` is healthy. For a pull request that is in the queue, `/pit queue repair` then lets it go first, and nothing else can land before it.

## Landing

The steps are the ones of section 3.3 of the spec:

1. Pit reads `main`, the pull request, the text of its requirements and the runs again. It reads the policy file only at its start. If only `main` or the list of workflows changed, it makes a new merge commit and tests that. If something changed that the approver has not seen, the pull request leaves the queue.
2. In one transaction, Pit checks the warnings, comparisons and approvals again and saves what it is going to do.
3. Pit moves `main` with `force=false`. GitHub refuses this if `main` moved in the meantime. If GitHub refuses it although `main` did not move, Pit waits a few seconds and tries again, at most five times.
4. Pit reads `main` back, saves the landing, makes the new clauses active, and deletes the branch.

If Pit stops at any point, it reads `main` first when it starts again. The table in `docs/adr/0001-landing.md` says what each case means. Pit remembers the name of each branch before it creates it, so it can always clean up. It never deletes a branch that is not in its own list.

After the landing, GitHub runs the workflows once more on `main`, for the same commit. A deployment often needs this run, so Pit cannot avoid these minutes.

## What changes in the spec

- **R1** says that `main` moves only to a tested commit. With choice A, this is true for every landing by Pit, but not for an admin who uses the button. The spec will say so, and the rule for `main` gets the admins as a second exception, only for pull requests
- Section 3.3 made a hidden ref and let a changed pull request stay in the queue. Now it is a branch, and a changed pull request leaves
- Sections 4.2, 5 and 6: no `pit.yml`, no runner, and no second try after a failed test

## The order (you write this)

One pull request at a time. The most important one goes first, each full day of waiting counts as one point, and the earlier one wins if two are equal. I write the function without its body, and its tests:

```go
// Next returns the entry to test now, or false if the queue is empty.
func Next(waiting []Entry, now time.Time) (Entry, bool)
```

The function is in `engine/internal/domain/order.go` and its tests are in `order_test.go`. The tests are switched off with `t.Skip` until you write it. An importance that nobody set counts as 3. Two entries with the same time are decided by the lower ID, and a time in the future counts as no waiting. Nobody can set the importance yet, and this plan does not say how. Until then the rule gives the order of arrival too.

The queue works without it in the order of arrival, so nobody waits for you. Batches and the failure search stay in v0.4.

## What to test on `pit-spike` first

The results are in `docs/adr/0002-test-on-a-branch.md`. All points are done.

The first test proved that the App can move a protected `main`. These points are new:

1. The way over the temporary branch: no run starts there, the workflow starts once on `pit/...`, and the commit lands
2. How fast the run appears, and what its fields say
3. **A pull request that changes a workflow.** The App has no permission for workflow files, and GitHub's guide does not say what happens. It could also accept the branch and refuse only the landing
4. The button is blocked for normal people, and works for an admin
5. A lost answer while landing, and then the same request again

For this, you give the test App one more permission (Actions, read) and accept it.

## Pull requests

| # | What | Checks |
|---|---|---|
| 1 | The test on `pit-spike` and its record | The five points above |
| 2 | `queue`, `ack`, `hold` and the comment. The policy file | AC11, AC17, AC18 |
| 3 | Making the commit and reading the runs | A pretended GitHub that is slow, wrong or silent |
| 4 | Landing, a stop at every step, `main` broken, `resume` | AC4, AC5, AC6, AC31, AC35, AC37, AC24 |
| 5 | The order: your function, with my tests | Tests with equal, old and important entries |
| 6 | 1,000 random runs of the whole queue. Every commit on `main` must have passed | AC7 |
| 7 | The guide: the two rules as files to import, `pit/**`, safe workflows | A friend lands a real pull request |

PRs 3 and 4 are `[DEV REVIEW]`. Each one also changes its part of `SPEC.md`.

## What the guide must tell people

The guide is `docs/merge-queue.md`, and the two rules are in `docs/rulesets/`.

- Give the `GITHUB_TOKEN` of the workflow only read permission
- A workflow that deploys must not run on `pit/**`
- A workflow in the policy file must not have `paths`, because then it may not start. A job that is skipped by a condition does not make a run fail, so GitHub still shows success
- If the workflow uses `concurrency`, its group must contain the name of the branch. Otherwise another run can cancel the one of Pit
- The runs use the minutes of the project

## What stays a risk

- **The tests of the project are the limit.** If they do not cover something, Pit lands it. Only a warning can find it before
- **People with write access are trusted.** They can already run code in the project's Actions with their own branch. The queue protects against mistakes, not against them
- **The laptop is a single place.** If it is off, the queue waits. Nothing is lost, and an admin can use the button
