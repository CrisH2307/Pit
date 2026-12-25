# The merge queue (v0.3)

Status: waits for approval. This is points 3 and 4 of `docs/design/second-review.md`. Better warnings (v0.2) come first, so nothing here blocks them.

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
| B | Which changed files need an extra yes (`/pit ack`)? | `.github/` always, and the files that the project lists | These files decide what the tests are, so a change could make them weaker without anybody seeing it. The approved plan also said dependencies. I would not hold these by default, because then every update of a package needs a person. A project can add them to the list |
| C | Can a pull request without a requirement enter the queue? | Yes, but only with `/pit ack` | The spec blocks it. Then somebody who fixes a typo must first write an issue and approve it. People would turn the queue off |

One new GitHub permission: read the runs of GitHub Actions (`actions: read`). The queue also needs the permission to write code, as planned from the start. No new dependency and no new secret.

**One thing to know before you say yes.** With the queue, the private key of the App can change `main`, because the App may pass the rule that protects it. Today a stolen key can only write comments. The guide must say this clearly.

## Entering the queue

`/pit queue` works only for approvers. It is the approval to merge, and Pit does not look at GitHub's own reviews. Pit refuses it, and lists everything that is missing at once, if:

- the pull request is closed, a draft, comes from a fork, or goes to another branch than the target branch
- it has a text conflict with `main`
- a linked requirement is not approved, or its text changed after the approval
- a warning about one of its requirements is open

These need `/pit ack <code> <reason>`:

- it has no requirement (choice C)
- a comparison is missing or was not possible
- it changes a protected file (choice B)
- an earlier run of the same content failed

The code works like the one for approvals: it stands for exactly the list that Pit showed, for this commit. A new commit or a new entry in the list makes a new code. Otherwise somebody could accept something that they never saw.

`/pit hold <reason>` takes a pull request out of the queue. `/pit resume` starts a queue again that Pit paused.

## Testing

1. GitHub already makes a test merge for each open pull request. Pit reads it and checks that its two parents are the current `main` and the current commit of the pull request. If not, Pit waits, because GitHub makes it in the background.
2. Pit makes its own merge commit with the same files and the same parents. The message has only the numbers of the pull request and its requirements. A title could contain `[skip ci]`, and GitHub would then start no tests.
3. Pit creates the branch `pit/<number>-<random>`. This starts the project's workflows.
4. Every 15 seconds, Pit reads the runs of this commit. For each workflow in the policy file, there must be a run of this file, started by a push, on this branch, for this commit, that is finished with `success`.

So Pit needs no Git, no copy of the code, and never runs the code of a pull request.

| What Pit sees | Result |
|---|---|
| Every workflow passed at its first attempt | Pass |
| One failed | `fail`. The pull request leaves the queue. The comment links the run |
| Passed only after somebody started it again | `flaky`. It leaves the queue, and needs `ack` to come back |
| Cancelled, or GitHub had a problem | `error`. It leaves the queue, and nobody is blamed |
| No run after 5 minutes | `error`. The comment says to add `pit/**` to the branches of the workflow |
| Not finished in time | `error`, with the time limit |

If tests fail, Pit looks at the last runs on `main` itself. If these failed too, `main` is broken: Pit pauses the queue and does not blame the pull request. `/pit queue repair` then tests one pull request that repairs `main`, and nothing else can land before it.

## Landing

This is section 3.3 of the spec and does not change:

1. Pit reads `main`, the pull request, its commit and the text of its requirements again. If something changed, it makes a new merge commit and tests that.
2. In one transaction, Pit checks the warnings, comparisons and approvals again and saves what it is going to do.
3. Pit moves `main` with `force=false`. GitHub refuses this if `main` moved in the meantime.
4. Pit reads `main` back, saves the landing, makes the new clauses active, and deletes the branch.

If Pit stops at any point, it reads `main` first when it starts again. The table in `docs/adr/0001-landing.md` says what each case means. Pit remembers the name of each branch before it creates it, so it can always clean up. It never deletes a branch that is not in its own list.

After the landing, GitHub runs the workflows once more on `main`, for the same commit. A deployment often needs this run, so Pit cannot avoid these minutes.

## The order (you write this)

One pull request at a time. The most important one goes first, each day of waiting counts as one point, and the earlier one wins if two are equal. I write the function without its body, and its tests:

```go
// Next returns the entry to test now, or false if the queue is empty.
func Next(waiting []Entry, now time.Time) (Entry, bool)
```

The queue works without it in the order of arrival, so nobody waits for you. Batches and the failure search stay in v0.4.

## What to test on `pit-spike` first

The first test proved that the App can move a protected `main`. These points are new:

1. A commit made out of GitHub's test merge starts the workflow once, and lands
2. How fast the run appears, and what its fields say
3. **A pull request that changes a workflow.** The App has no permission for workflow files, and GitHub's guide does not say what happens. If GitHub refuses it, an admin merges it with the button (choice A)
4. The button is blocked for normal people, and works for an admin
5. A lost answer while landing, and then the same request again

For this, you give the test App one more permission (Actions, read) and accept it.

## Pull requests

| # | What | Checks |
|---|---|---|
| 1 | The test on `pit-spike` and its record | The five points above |
| 2 | `queue`, `ack`, `hold`, `resume` and the comment. The policy file | AC11, AC17, AC18 |
| 3 | Making the commit and reading the runs | A pretended GitHub that is slow, wrong or silent |
| 4 | Landing, a stop at every step, `main` broken | AC4, AC5, AC6, AC31, AC35, AC37, AC24 |
| 5 | The order: your function, with my tests | Tests with equal, old and important entries |
| 6 | 1,000 random runs of the whole queue. Every commit on `main` must have passed | AC7 |
| 7 | The guide: the two rules as files to import, `pit/**`, safe workflows | A friend lands a real pull request |

PRs 3 and 4 are `[DEV REVIEW]`. Each one also changes its part of `SPEC.md`.

## What the guide must tell people

- Give the `GITHUB_TOKEN` of the workflow only read permission
- A workflow that deploys must not run on `pit/**`
- A workflow in the policy file must not have `paths`, because then it may not start. A job that is skipped by a condition does not make a run fail, so GitHub still shows success
- The runs use the minutes of the project

## What stays a risk

- **The tests of the project are the limit.** If they do not cover something, Pit lands it. Only a warning can find it before
- **People with write access are trusted.** They can already run code in the project's Actions with their own branch. The queue protects against mistakes, not against them
- GitHub may change how it makes test merges. Pit checks the parents each time, so a change stops the queue but cannot land a wrong commit
