# Pit: Build Specification v1.2

Owner: CrisH2307. Status: ready for planning. Target: 14 working days.

**Changes in v1.2:** three public releases with early warnings first, polling as the main input, Pit runs on the user's computer, analyzer in Go, AI provider rules, a defined required suite, superseding, approvers, a target branch setting. The diagrams in `docs/` still show v1.1.

**Changes in v1.1:** early warnings on issues that block at queue time, Slack notifications, two-level AI, scaling plan, design patterns. The web page moved out of the MVP.

**Words used here.** `main` means the target branch. It is a setting, so a repository that merges into `qa` first can use Pit on `qa`. An **approver** is a person named in the policy file, and "maintainer" means the same person.

## 1. What we are building

**One sentence:** a GitHub App and merge queue that checks whether pull requests meet their approved requirements, alone and together, and merges only the exact commit it tested.

**The problem it solves**

- PR A adds "users can delete their account". Its tests pass.
- PR B adds "invoices are kept for 7 years". Its tests pass.
- Merged together, deleting an account also deletes its invoices. Git reports no conflict, but a requirement is broken.

**What makes it different**

1. Requirements are approved when the issue is created, before code exists. They are not guessed from the finished code.
2. A new issue is compared with the requirements already active in `main`, so conflicts are flagged before anyone writes code.
3. Waiting PRs are checked against each other's requirements.
4. Requirements stay active after merging, so every later PR must respect them.

**Goals**

- G1. When merging by Pit is on, `main` only ever moves to a commit that passed every required check. The one exception is an admin who uses GitHub's merge button.
- G2. Every issue and PR gets one clear comment with cautions and evidence-based scores.
- G3. Every decision can be explained from the database alone.
- G4. CI minutes and AI tokens per merged PR are measured and kept low.
- G5. People hear about decisions that need them in Slack, without noise.
- G6. Failed work returns with a handover note that a person or agent can act on.

**Non-goals for v1:** proving code is correct, writing fixes, several repositories, running code from forks, testing several candidates in parallel, squash or rebase merges, a service hosted by us, a web page, email, Redis, sharding, a CDN, architecture rules.

## 2. Architecture

```
GitHub <--polling--- engine (Go) <------> Postgres
   |                   |   |
   +--webhooks-------->|   +--> AI provider        drafts clauses, suggests clashes
      (optional)       +------> runner (Go)        runs PR code in containers
                       +------> Slack              one-way notifications
```

| Part | Language | Quality attribute it serves | Allowed to do |
|---|---|---|---|
| engine | Go | Safe concurrency, race detector, single binary | The only writer to Postgres and GitHub |
| analyzer | Go package inside the engine | One program to install. The AI cache, limits and budget stay in one place | Text in, checked JSON out. No database or GitHub access |
| runner | Go | Isolation | Holds Docker access, never holds GitHub credentials. The engine sends it a source archive with each job |
| Postgres | SQL | Strong consistency, durability | One store for state, jobs, cache and audit |

TypeScript is used by the demo app, and by the web page after the MVP.

**How people run it:** each user runs Pit on their own computer with Docker Compose, with their own GitHub App and their own AI key. Nothing needs a public address.

**Warnings-only mode** is the default. Pit reads issues and PRs and writes only comments and check runs. It never updates a branch and never runs code. Merging by Pit must be turned on, and needs the rulesets in section 3.3.

**Why no Redis or Kafka:** a second store could disagree with the first. At this size Postgres handles the queue, and job changes share a transaction with state changes.

**Consistency over availability:** if GitHub or Postgres is unreachable, merging stops. Waiting is acceptable. A wrong merge is not.

## 3. Consistency rules

These rules must never be broken.

- **R1.** When merging by Pit is on, Pit moves `main` only to a SHA with a complete passing run. An admin can still use GitHub's merge button in an emergency. Pit then says in the comment that the result was not tested.
- **R2.** Every result stores the inputs it used: head SHA, base SHA, requirement revisions, check suite version, policy version. If any input changed, the result is history and cannot authorise a merge.
- **R3.** `fail`, `error`, `flaky`, `unknown` and `not_run` never count as `pass`.
- **R4.** Each repository has at most one open landing.
- **R5.** AI output can raise a caution or suggest a scenario. It can never approve a merge.

### 3.1 Receiving events

**Polling is the main input.** The engine compares GitHub with the database at startup and every 60 seconds, and requests a refresh job for each difference. It reads all items at startup and once per hour, and only the changed ones in between. The first scan of a repository only records what is there, so old issues do not get a wave of comments. This repairs lost events and works on a computer with no public address.

**Webhooks are optional** and only make Pit react faster. When they are on:

1. Verify the webhook signature.
2. In one transaction, save the delivery (unique on `X-GitHub-Delivery`) and request a refresh job.
3. Return 202 within 1 second. GitHub marks a delivery failed after 10 seconds and does not retry it.

In both cases the job fetches current state from GitHub. A payload is only a hint, so duplicates and wrong order do no harm.

If an event arrives while a refresh is running, the refresh must run again. Use `wanted_rev` and `done_rev` counters per object and job type.

### 3.2 Jobs

- Claim with `FOR UPDATE SKIP LOCKED`, a lease based on database time, and a fencing token that grows on each claim.
- A job can only complete with its current token, so a slow old worker cannot overwrite a newer result.
- Delivery is at least once. Every handler must be idempotent.

### 3.3 Landing

Do not use the pull request merge endpoint. It can check the PR head but not the base, so it could create a combination nobody tested.

1. Let GitHub merge the PR with a copy of `main` on a temporary branch `pit-tmp/<random>`. Make a merge commit of the same files with `main` and the PR as its parents, and put it on a new branch `pit/<number>-<random>`. This starts the workflows of the project. The names of both branches are saved before they exist, so Pit can always delete them, and it deletes no other branch. If GitHub refuses to delete one, Pit tries again after six hours.
2. Every 15 seconds, read the runs of that exact SHA on that branch. For each workflow in the policy file, at least one run must exist, and all must succeed at their first attempt.
3. Fetch `main`, the PR, its requirement issues and the runs again. If one differs from what Pit knows, save it first and look again.
4. In one transaction: lock the clauses, recheck all inputs, check that there is no open early warning and no unfinished comparison that nobody acknowledged, and save the time as the land intent. From here on, nothing about the PR stops the landing, not even `/pit hold`.
5. Update `main` to the tested SHA using the update-reference API with `force=false`. GitHub rejects this if it is not a fast-forward.
6. Read `main` back. In one transaction, record the landing, activate the requirement revisions that the approver saw, and retire the clauses they supersede. If a newer revision became active in the meantime, that one stays. If GitHub refused step 5 although `main` did not move, try the same SHA again, at most five times (`docs/adr/0001-landing.md`).

| Event | Response |
|---|---|
| `main` moved during testing | Discard the candidate and rebuild at once |
| PR or requirement changed before step 4 | Discard the candidate and take that PR out of the queue |
| A new early warning opened before step 4 | Discard the candidate, take that PR out of the queue, notify |
| PR changed after step 4 | Land the tested head. If GitHub leaves the PR open, comment that it is partly merged and that newer commits are not included. It needs a new `/pit queue` |
| Crash or timeout at step 5 | On restart read `main`, then finish or safely retry the same SHA |
| `main` was forced backwards or is gone | Pause the queue and ask a maintainer |
| GitHub refuses step 5 five times | Pause the queue and ask a maintainer to check the rulesets |

Use two repository rulesets, because bypass is granted for a whole ruleset:

- **Restrict updates**, with two bypass actors: the App, and admins only for pull requests. Admins can then use the merge button when Pit is off, but cannot push.
- **Block force pushes and deletions**, with no bypass actor, so even the App cannot rewrite `main`.

On GitHub Free, rulesets exist only for public repositories. Where they are missing, Pit stays in warnings-only mode.

## 4. Requirements

An issue becomes numbered clauses, each testable. Example: `#12.2 Invoices remain readable for 7 years after creation`.

1. The analyzer drafts clauses and lists what is unclear: actor, trigger, outcome, limits, example. If the issue has a list below a heading `Requirements`, these are the clauses and no AI is asked. The heading can also be `Requirement` or `Acceptance Criteria`, or both joined, with a number or an emoji. If there are both, only `Requirements` counts, and the comment says so. Pit reads the HTML that GitHub makes out of the text and not the Markdown, so hidden text such as an HTML comment is left out. A ticked box is not a new text, but another picture or another address of a link is. An issue from before Pit's first scan is read after its next edit, or when it is opened again. If Pit cannot make a draft, the comment says "Not analysed" and why. If it sees a probable mistake in the form, such as `##Requirements` without a space, it names the mistake and how to repair it. It shows a corrected text to copy only if it understood every line. A guess never becomes a draft. If a clause has more than one line, the comment asks the approver to check it.
2. The bot asks specific questions, such as "Should invoices survive account deletion?"
3. A maintainer approves with `/pit approve <code>`. The code is random and stored with the exact text, so nobody can approve a text that changed after it was read. A hash would allow a trick: the author prepares two texts with the same short hash. Before Pit saves the approval, it reads the issue again.
4. Editing the issue creates a new unapproved revision and pauses linked PRs. After its clauses were active, an edit changes nothing, so `#12.2` always means the same words.
5. A PR links with a line `Requirement: #12`. A line in code or in a quote does not count. The links of a merged PR are fixed when Pit first sees the merge. A PR cannot enter the queue if a requirement that it names is not approved, is retired, or belongs to a closed issue, because Pit does not compare closed issues. Without any requirement, it needs `/pit ack`.
6. After landing, clauses stay active until an approver retires them. In warnings-only mode the approved revision becomes active when Pit sees that a person merged the linked PR, and the clauses it supersedes retire in the same transaction. The time of the approve command and the time of the merge decide which one was first, not the order in which Pit sees them. Before that, Pit reads the issue again, so an edit just before the merge counts. A draft that nobody approved never becomes active. Clauses of an issue labelled `baseline` describe what already exists, so they become active when an approver uses `/pit approve <code> baseline`. The label alone does nothing, because people who are not approvers may be able to add it. To find the first rules, an approver writes `/pit baseline` on an open issue. The AI then proposes up to 20 rules from the README and the newest closed issues that approvers opened. Each rule needs a word-for-word quote of its source, otherwise Pit drops it. A proposal never counts: a person copies the rules into the issue, and an approver accepts that text. Issues of other people are left out, because a stranger could slip in a rule.
7. To change an active clause, a new issue has a line `Supersedes: #12.2`. The draft shows the old words, and only one approved issue at a time can replace a clause. The old clause stays active until the new one lands, and both changes happen in one transaction. Retiring first would leave `main` unprotected, and retiring later would block the new PR.

Each clause has zero or more **checks**: HTTP steps and assertions written as data and stored outside the repository being tested. Clauses without a check are shown as "not checked".

### 4.1 Early warnings: warn first, block at the end

When an issue is created, edited, approved or opened again, or when its clauses become active, compare its clauses with every active clause and every approved clause of another open issue. Comparing again at approval catches two new issues that were both drafts at first. Drafts of other issues, retired clauses, and approved clauses of a closed issue are not compared.

1. One AI call compares all new clauses with up to 50 old ones, newest first. More calls follow until all are done or the budget stops. The comment lists clauses that were left out as "not compared". Pit continues later and at each start. When the inverted index from section 6.2 exists, it decides which clauses go first.
2. For each clash, the analyzer must name both clauses, quote both word for word, and give one reason. Pit drops a clash that is not true to the clauses, keeps the others, and says in the comment that the answer was not complete. One call gives at most 10 clashes.
3. Save a `warning` and show it in the issue comment. Nothing is blocked yet. Once the new clause is approved, the other issue shows the warning too.
4. Every PR linked to one of the two issues shows the open warning once both clauses are approved or active. Before that, a draft of a stranger could fill other PRs with warnings.
5. A PR cannot enter the queue while a warning is open or while a comparison for the current revision is still running. If a comparison failed, an approver can accept that with `/pit ack`. The landing transaction checks again (section 3.3).

```
OPEN --> RESOLVED    one of the two clauses is retired, replaced or gone
     --> DISMISSED   a maintainer used /pit dismiss <warning-id> <reason>
```

A warning belongs to the exact words of two clauses, so its number always means the same two sentences. The AI can answer differently each time, so a warning never closes because the AI does not repeat it. After an edit, the comment still names it until the AI finds the clash in the new words, which gives a new number, or until an approver accepts the new text. A dismissed warning stays dismissed while both clauses have the same words. The reason and the approver are stored. While an issue is closed and its clauses are not active, its warnings do not count.

An issue gets at most 20 calls for comparisons and proposals per day. Comparisons get at most 3 of them if its author is not an approver and nobody has approved its current text. Otherwise a stranger could use up the budget.

| Stage | Effect of an open warning |
|---|---|
| Issue created | Warn only |
| Requirement approved | Allowed, the warning stays open |
| PR opened and checked alone | Allowed, the warning is shown |
| PR ready to ship (`/pit queue`) | **Blocked until a maintainer resolves it** |

Why block at queue entry and not only at landing: a blocked PR would otherwise waste container minutes. A passing AI scenario does not close a warning, because of rule R5.

**Why not only shared entities:** "users can delete their account" and "invoices are kept for 7 years" share no entity. A PR has foreign keys that link them, but an issue has no code yet, so an index alone would miss the main example of this document.

A pair linked by `Supersedes` does not open a warning.

**Limits.** The bot sees an issue only after it is posted. A detector like this misses real conflicts, so the queue checks in section 6.2 stay as the second net. A new repository has no active clauses, so a maintainer seeds a baseline, with the help of `/pit baseline` (section 4, item 6).

### 4.2 The required suite and `pit.yml`

In v0.3, the required suite is the list of workflows in the policy file, and GitHub Actions runs them (section 3.3). The rest of this section is for a runner of Pit itself, which has no date.

The required suite of a commit is:

- the checks of all active clauses, except those superseded by a PR in this commit, plus
- the checks of clauses linked to the PRs in this commit, plus
- confirmed scenarios (section 6.2) whose clauses are all in the two groups above.

It is computed again for every commit tested, including each prefix in the failure search. A check for a feature that is not in the commit is not part of its suite. Otherwise it would fail on `main`, and Pit would report a healthy `main` as broken.

`pit.yml` in the user's repository says which package manager to use, how to build and start the app, which services it needs (Postgres in v1), and which address shows that it is ready. Pit reads it from `main`, so a PR cannot quietly change its own rules. A PR that adds or changes `pit.yml` is held until an approver uses `/pit ack` for that exact head SHA. It is then tested with its own version, because the old one may no longer start the app and an untested one could block every later PR. v1 supports one web app with an HTTP API.

## 5. Scoring

Separate scores and no total. Technical difficulty comes last because it affects no decision. A total would let high importance hide high hazard. Scores inform people and order work. Only checks and holds decide merges.

| Score | Rule | Shown as |
|---|---|---|
| **Confidence (PR)** | Clauses with a passing check at this head | "3 of 4 checked, 1 failed" |
| **Confidence (issue)** | Present fields among actor, trigger, outcome, limits, example. "Unknown" if a person wrote the clauses, because no analyzer looked for the fields | "3 of 5 specified (missing: limits, example)" |
| **Importance** | P0 = 8, P1 = 6, P2 = 3, P3 = 1, plus up to 2 for blocked issues | 0 to 10, or "Not set" |
| **Hazard** | Highest matching rule: confirmed clash 10; deletion, migration or auth 8; public API 6; other code 3; docs 1 | 0 to 10 |
| **Technical difficulty** (after v0.3) | Up to 4 for size, 3 for modules touched, 3 for shared tables or routes | 0 to 10 |

Rules that keep scores honest:

- Never ask the AI how confident it is. Research shows self-reported confidence is too high.
- Missing evidence is "Unknown", never 0.
- Every score lists its reasons and the SHA it describes.
- AI may raise hazard with quoted evidence. It may never lower it.
- Say "checked", never "safe" or "90% correct".
- Weights live in one versioned policy file.

## 6. Algorithms

### 6.1 Job scheduling (low cost per task)

Landing recovery runs first, then queue runs. Other jobs are ordered by:

`(importance + waiting_hours) / max(1, estimated_minutes)`

Short, important work goes first, and waiting time prevents starvation. Unset importance counts as 3. Estimates use the median of past runs. Scores grow at different speeds, because each one is divided by its own estimate. The order therefore changes while jobs wait, so a heap or index with stored scores becomes wrong. v1 calculates the score when a job is claimed and sorts the pending jobs, which is fast enough for hundreds of them.

Cost controls:

- Combine events for the same PR within 30 seconds. A new head cancels jobs for the old head.
- Run cheap steps first: text conflict, rules, AI, then containers.
- Cache AI results by model, prompt version and input hash. Cache test evidence by git tree, suite version and image digest.
- Use two AI levels from v0.4, described below. Until then, use one tested model for everything.
- Reserve AI budget before each call, with the highest possible cost. If the real cost is not known, the reserved one counts. A day (UTC) can use a tenth of the monthly budget, and issues that other people than approvers opened can use half of that. One issue gets at most 5 different texts per day, and one text at most 2 calls. When the budget is used up, record `not_run` and try again on the next day. Every `not_run`, for any reason, needs an approver to acknowledge it before the PR can queue.

**AI provider.** Pit calls any OpenAI-compatible endpoint, set in the policy file. Users bring their own key. Issue and PR text goes to that provider, and the README must say so.

- The policy file lists the allowed models. Each entry has the name to request, the names accepted in the answer, and the input and output price. Providers often answer with a longer or dated name, and the price is needed for the budget. Always name a model, never use automatic routing.
- Read which model really answered, from the `X-Routed-Via` header or the `model` field. Store it with the result. An answer from a model that is not allowed, or from an unknown one, is `not_run`, never "no conflict".
- After 45 seconds or an error, try one other allowed model, then record `not_run`. Until there is a second model, Pit tries the same one again.
- A call that the server refused (it is off, busy, or does not accept the key or the address) costs nothing and does not count. An error about the text itself does count. After a change of the model settings, every text is a new question.
- The budget stops at 5 US dollars per month unless the user changes it.
- A model is allowed only after it was tested on labeled issues, counting missed conflicts and false warnings. The test in this repository has 70 issues and 50 clauses, because with 3 clashes a model that finds only 60% of them still passes in 22% of the runs.
- Free routers such as FreeLLMAPI are for development only. They can switch to a weaker model when a daily limit is reached, and their free tiers are not meant for production.

**Two-level AI (v0.4).** A cheap model answers first. Call the stronger model when any of these is true:

- the output does not match the schema
- a quoted clause does not appear in the source text
- the text touches deletion, money, login or personal data
- the cheap model reports a possible conflict, which needs confirmation

Never escalate on the model's own confidence. The dangerous error is a cheap model that wrongly says "clear", so the evaluation runs both levels on every item and counts these silent misses. Record provider, model and prompt version for each result. Text from a private repository goes to an AI only if the policy file says `"private_repositories": true`. Pit asks GitHub before each question, because an owner can make a repository private at any time. Free providers are for public repositories only.

**Rate limits.** One token bucket per destination: GitHub writes, Slack, each AI provider. Slack allows about one message per second per channel. When a bucket is empty the job returns to the queue with a later start time. It never sleeps while holding a lease. Always obey `Retry-After`.

**When CI fails**

| Cause | How it is recognised | Action |
|---|---|---|
| `main` is broken | Base fails its own checks | Pause the queue, notify, blame nobody. For a PR in the queue, an approver can write `/pit queue repair`. It goes first, and it lands only if its own full suite passes. This ends the pause, and so does `/pit resume`. If no finished run tells the state of `main`, say so. If the landing of a repair fails, that reason takes the place of the broken `main`, and only `/pit resume` helps |
| The PR broke it | Fails alone on a healthy base | Handover note |
| Two PRs clash | Pass alone, fail together | Hold both, notify |
| Flaky test | Somebody started the run again, and it did not fail | Block landing, mark `flaky` |
| Runner or network | A run was cancelled or has no clear result | Test once more with a new commit. Then take the PR out, blame nobody |
| No run after 5 minutes, or not finished in time | The clock of the database | Take the PR out and say what to check |
| GitHub refuses a step three times | An answer like 403, not an outage | Take the PR out and name the missing permission |

### 6.2 Finding PRs that may clash

1. Build a footprint per PR: files, routes, database tables, requirement entities (such as `invoice`), plus tables linked by foreign key.
2. Use an inverted index from key to PRs and active clauses to find overlaps.
3. Rank pairs by shared keys. Rare keys count more than common ones.
4. Send at most the top 5 pairs per PR to the analyzer. It must quote both clauses and return a scenario as JSON HTTP steps.
5. Run the scenario on the combined commit.

Cost: O(n * f) to index n PRs with f keys, O(n^2 * f) worst-case pairing, at most 5n AI calls.

| Scenario result | Action |
|---|---|
| Assertion fails | Hold both PRs. A maintainer confirms or dismisses it |
| Passes | Record as evidence |
| Cannot run | Show a caution, blame nobody |

A confirmed scenario becomes a permanent check. Pairs that overlap but were not examined are listed in the comment and need `/pit ack` before landing together.

### 6.3 Merge queue

Order by importance plus one point for each full waiting day, then by enqueue time, then by the lower ID. The enqueue time is the time of the command on GitHub. Pit reads several commands in one round and runs them in any order, so it starts no test while an earlier command did not run yet. A command that failed three times no longer holds up the queue. An enqueue time in the future counts as no waiting. An importance that nobody set counts as 3. Until people can set it, the queue works in the order of arrival. Test one candidate at a time with up to `k = 4` PRs. Until v0.4, `k` is always 1.

From v0.4, choose `k` from the failure rate per PR, not per batch. If 10% of PRs fail, about 34% of batches of 4 fail, so a limit on batch failures would switch between 1 and 4 again and again. Go down to `k = 1` above 12% and return to 4 below 8%. These limits are starting values for the evaluation. Failed batches cost extra runs.

```
if base fails its own checks: pause, blame nobody, accept only one repair PR
build merge chain, eject text conflicts
run full suite on the final commit
if pass: land
else:
  low = 0 (known pass), high = k (known fail)
  while high - low > 1: test the middle prefix, move low or high
  p = PR at position high
  test p alone, then p with each earlier PR
  p fails alone            -> return p
  pair fails               -> hold both
  no pair explains it      -> hold the whole group
  rebuild and retest the rest
```

The search always ends at a passing prefix next to a failing one, so `p` is where the failure appears. It might not be the first failure in the batch, so always retest what remains.

For `k = 4`: 1 run when all pass, at most 7 runs to diagnose a failure, compared with 4 for one-at-a-time testing. Retries of failed runs and the retest of the remaining PRs come on top, and the evaluation reports them.

Pit does not start a failed test again, because that costs minutes and a flaky test cannot land in any case. The same commit needs `/pit ack` after a failure. Infrastructure errors never blame a PR.

**Owner writes these by hand:** the inverted index, the queue ordering, and the failure search. Optional fourth: the token bucket. Everything else can be delegated.

## 7. Data model

Evidence tables are append-only. Current state is a pointer to evidence.

| Table | Key contents |
|---|---|
| `deliveries` | delivery ID (unique), event, item number, time. The payload is not kept, because it is only a hint |
| `repos` | name, times of the first and the last poll, target branch. Later: its SHA, mode, queue status, policy version |
| `work_items` | PR or issue number |
| `snapshots` | item, number of the snapshot, PR or issue, state, title, body, HTML of the body, author, head SHA, base branch, if it is a draft PR, time. Later: base SHA |
| `requirements`, `clauses` | issue, revision, hash of the text, clauses, questions, fields that are present, or the reason why there is no draft, code, approver, times of approval and activation, time and reason of the retirement. Later: entities |
| `replacements`, `links` | the clauses that a requirement supersedes. The issues that a PR names, and when it was merged into the target branch |
| `checks` | clause, version, steps, assertions, source |
| `jobs` | one row per item and kind: state, `wanted_rev`, `done_rev`, lease, fencing token, attempts. Later: input hash, estimate |
| `runs`, `check_results` | SHA, tree, image, suite version, result, log location, seconds |
| `analyses` | one row per AI call: item, model and its settings, prompt version, input hash, state, reserved and real cost, model that answered, output or reason. It is also the cache and the budget |
| `proposals` | issue, texts that Pit read, proposed rules with sources and quotes, or the reason why there are none, time |
| `scores`, `pair_findings` | input hash, output, reasons |
| `pulls` | commit, base branch, names of the changed files, if the list is complete, if it comes from a fork |
| `queue_codes`, `queue_entries` | code and the facts that it stands for. Who queued a PR and why, if it repairs `main`, when it left, and the result |
| `warnings` | both clause revisions, quotes, state, resolved by, reason |
| `notifications` | event ID, channel, state, attempts, sent time |
| `candidates` | queue entry, base SHA, head SHA, required workflows, names of both branches, merge SHA, times of the start and the pass, result, reason, run that decided, if the branches are gone, target branch, time of the land intent, number of tries. For batches later: members and their order |
| `pauses` | reason, commit of `main`, failed run, times, who ended it |
| `commands` | comment ID (unique), text as first read, actor, if it was edited, result, the reaction that Pit still has to add |
| `decisions` | actor, action, reason, evidence IDs, time |
| `handovers` | target, revision, body, delivery state. Pit's comments have no table: each run reads the real ones from GitHub |

Constraints: unique delivery ID, one open candidate per repository, one open pause per repository, one active queue entry per PR, one open warning per clause pair, one notification per event and channel, one command per comment.

## 8. Bot behaviour

One comment per issue or PR, edited in place and found by a hidden marker. When inputs change it first shows "Rechecking". A comment never keeps an older revision: GitHub has no "write only if unchanged", so a slow request can put an old text or a second comment there for a short time. Pit looks again about 90 seconds after each write and repairs both. Pit does not start a comment on something that is already closed, except to answer a command. If somebody edits the hidden marker away, Pit no longer knows that comment and writes a new one.

```
Pit: HOLD   (head a1b2c3, requirement #12 rev 3)

Adds account deletion.
Caution: together with PR #8, deleting an account removes its invoices.

Confidence            3 of 4 clauses checked, 1 failed
Importance            8/10   P0
Hazard                10/10  confirmed clash with #8

Not checked: email notice
Next: a maintainer decides whether invoices survive deletion
```

Also publish a check run on the head SHA of an open PR. It names the linked requirements and the number of open warnings. It is always `neutral`, so it informs and never blocks a merge. Without the permission `checks: write`, Pit works without it.

The comment on an open PR and the page behind this line show the words of the approved and active clauses that the PR names. Drafts and retired clauses are left out, so a stranger cannot fill a PR with text. If there is no room for all of them, the comment says how many are missing.

**The queue.** With `queue` in the policy file, the comment on a PR shows everything at once that keeps it out of the queue. If nothing does, it shows `/pit queue <code>`. If an approver must accept something first, it shows the list and `/pit ack <code> <reason>`, which also queues the PR. This list has: no requirement, a comparison that failed, an AI answer that was not completely usable, a protected file, more files than GitHub lists, and tests of the same commit that failed before or passed only at a second try. A file is protected if it is in `.github/` or if the policy file names it. Its old name counts too after a move.

The code is random and stands for exactly one commit, base branch, set of requirement revisions and list. Without a code, an author could push a commit between the look of the approver and the command. If one of these changes or a warning opens, the PR leaves the queue. A shorter list or a comparison that is still running does not take it out, but Pit does not land it before the comparison ends.

Commands: `approve`, `queue`, `hold`, `resume`, `ack`, `confirm`, `dismiss`, `retire`, `baseline`. Only approvers may use them, and the policy file lists the approvers. Check this when the command runs, not when it arrives. Store the comment ID, so one comment never acts twice. A program that uses an approver's own GitHub account cannot be told apart from that person. `ack` and `dismiss` need a reason and expire when inputs change. A comment that was already edited when Pit first reads it does not run, because other people can edit it too. GitHub gives times in whole seconds, so Pit cannot see an edit in the same second. An approver is told to write a new one. When the answer is in the comment, Pit puts a reaction on the command: thumbs up if it worked, and a confused face if the approver has to correct something. The comment shows the answer to the newest command only. If GitHub refuses a reaction or cannot take it for 10 minutes, Pit gives up. Pit does not answer people who are not approvers, and does not react to them.

### 8.1 Slack notifications

GitHub comments hold the full details. Slack only tells people that something needs them.

1. Save the notification in the same transaction as the decision (outbox pattern), so a crash cannot lose it.
2. A notifier worker inside the engine claims it as a normal job and posts to a Slack incoming webhook.
3. On 429 or an error, retry later. After 5 attempts mark it `failed`. A Slack failure never blocks or changes a merge decision.

| Event | Slack? |
|---|---|
| Early warning opened | Yes |
| PR blocked by an open warning | Yes |
| Two PRs held for a clash | Yes |
| Queue paused, or `main` is broken | Yes |
| Third failed handover | Yes |
| PR landed, score changed, check passed | No, GitHub comment only |

```
HOLD: PR #7 and PR #8 clash
Deleting an account removes its invoices.
Needs: a maintainer decision
Open: <link to the PR comment>
```

- One-way only. Decisions are made with GitHub commands, where permissions and history already exist.
- Delivery is at least once. If the engine stops after sending but before saving, one duplicate message is possible. That is accepted.
- Escape `&`, `<` and `>` in issue and PR text so nobody can trigger `@channel` through a title.
- Send titles and links, never code, logs or hidden-check details. The webhook URL is a secret.

## 9. Handover

Stored as JSON, shown as Markdown.

```json
{
  "schema": 1, "id": "ho_42", "attempt": 1,
  "pr": 7, "head_sha": "a1b2c3", "base_sha": "d4e5f6",
  "requirements": [{"issue": 12, "revision": 3}],
  "reason": "CROSS_PR_REQUIREMENT_FAILURE",
  "expected": "Invoice is readable after account deletion",
  "observed": "Invoice returns 404",
  "reproduce": ["create invoice", "delete account", "read invoice"],
  "related_prs": [8],
  "must_not_break": ["#12.1"],
  "not_checked": ["#12.4 email notice"],
  "open_questions": ["Should invoices be anonymised?"],
  "next_owner": "maintainer",
  "done_when": "The combined check passes"
}
```

Reasons: `REQUIREMENT_FAILURE`, `CROSS_PR_REQUIREMENT_FAILURE`, `TEXT_CONFLICT`, `UNDERSPECIFIED`, `FLAKY`, `INFRASTRUCTURE`.

- The receiver must stop if any SHA or revision is out of date.
- For hidden checks, describe the behaviour but not the test source or exact inputs, so the fix cannot be hard-coded.
- After 3 failed attempts, a person takes over.

## 10. Security

- PR code is built and runs as non-root, without secrets or internet access, with CPU, memory and time limits.
- Only one step may use the network: installing dependencies. Pit runs its own fixed command for each package manager, with install scripts turned off. The step sees only the manifest, lockfile and package manager settings from `main`, and no other files. A PR that changes one of these files is held, and after an approver accepts that head SHA, its versions are used the same way.
- Checks call the app from a separate container. A PR cannot edit them or fake an exit code.
- Changes to dependencies, CI files or test configuration are held for a person.
- Disable git hooks and submodules when building candidates. Candidate branches must not trigger GitHub Actions.
- Treat issue text, PR text and code as untrusted. The analyzer has no tools, and its output must match a schema.
- Escape mentions and links in bot comments.
- Containers are not a perfect boundary, so Pit builds and runs only PRs from branches in the same repository. It never fetches or runs code from a fork.
- The policy file is on the computer that runs Pit, never in the tested repository. Otherwise a PR could add an approver or send the AI key to another server. The `policy/` folder here holds only an example.
- The page of `./setup` creates the GitHub App and gets its private key. Only this computer can open it, with a secret address from the terminal. A code from GitHub counts only with the random state of the last form, so that a website cannot make Pit use an App of somebody else. The page never shows a key and never overwrites a file.
- Checks used in the evaluation stay in a private place, because this repository is public.

## 11. Code structure and maintainability

```
engine/cmd/{engine,setup,modeltest,runner}
engine/internal/domain     pure rules: states, warnings, scoring, queue order, failure search
engine/internal/{intake,jobs,queue,store,github,comments,notify,ai}
engine/internal/analysis   clause drafts, clash suggestions
schemas/                   JSON Schemas for AI output, pit.yml and handovers
migrations/  policy/  docs/adr/
```

The demo app is a separate repository, because Pit controls its `main`.

1. `domain` has no database, network or clock access. Pass time in as a value.
2. PR states change only through one `Transition(state, event)` function.
3. Only `queue/land.go` may update `main`.
4. GitHub, runner and AI provider sit behind interfaces with fakes for tests.
5. Generate types from `schemas/`. Never write the same type by hand twice.
6. Never keep a transaction open during a network call.
7. One short decision record per major choice in `docs/adr/`.
8. CI runs formatting, linting, tests and `go test -race`.
9. Small commits, one idea each, authored by the owner.

### 11.1 Design patterns

Use a pattern only where it removes real complexity.

| Pattern | Where | Why |
|---|---|---|
| Adapter | GitHub, Postgres, Slack, AI providers | Swap or fake the outside world |
| Strategy | Queue ordering, AI level choice | Compare policies in the evaluation without changing the queue |
| Decorator | Around the AI client: `Cache(RateLimit(Fallback(client)))` | Each concern is separate and testable. A cache hit uses no rate limit |
| Facade | `analysis.Run(issue)` | Callers do not know about index, cache, levels and storage |
| Factory | One function that builds the AI client from config | One place knows the concrete types |

`Fallback` tries one other allowed model. With this order one rate-limit token covers a call and its fallback, so keep it at one and let the job queue handle longer waits.

### 11.2 Scaling plan

Worked example: 1,000 PRs per day with 5 test minutes each.

- Events: about 1 every 86 seconds. Not a problem.
- Tests: 5,000 minutes per day, so about 4 busy runners. **This is the bottleneck.** Batching, caching and early blocking all reduce it.
- GitHub writes: general limit of 80 content-creating requests per minute and 500 per hour, so one edited comment is better than many new ones. Pit itself stops at 400 per hour and waits at least 1 second between two writes.

| Tool | MVP | Add it when |
|---|---|---|
| Message queue | Postgres | Job claiming becomes a measured limit |
| Cache | Postgres table | Several engines need shared data faster than Postgres gives it. Then Redis, for cache only |
| Log storage | Local disk behind an interface | Logs outgrow one machine. Then blob storage |
| Partitioning | No | Event or run tables outgrow memory. Partition by month |
| Sharding | No | One database cannot take the writes. Shard by `repo_id`, because no decision crosses repositories |
| CDN | No | Not expected. Data is private and has few readers |

## 12. Acceptance criteria

Each one is an automated test.

- **AC1.** Ten copies of one delivery create one refresh job.
- **AC2.** Shuffled, dropped and mid-job events reach the same state as GitHub after reconciliation.
- **AC3.** A worker with an expired token cannot save a current result.
- **AC4.** If `main` moves after testing, the candidate does not land.
- **AC5.** If a PR head or requirement changes before the land intent, the candidate does not land.
- **AC6.** Stopping the engine at each landing step never loses or repeats a landing.
- **AC7.** In 1,000 random queue simulations, every landed SHA has a complete passing run. Run with `k = 1` first, and with batches in v0.4. CI plays 20 of them. The comment of `TestAC7_RandomQueues` shows how to play all of them.
- **AC8.** With no early warning raised, PRs A and B pass alone, are held together, and the comment quotes both clauses.
- **AC9.** With no early warning raised, if B already landed, A is held.
- **AC10.** Editing tests or returning a fake exit code cannot pass a check.
- **AC11.** An AI timeout, invalid output or empty budget is shown as "not compared", never as a pass or "no conflict". Without an acknowledgement the PR cannot queue.
- **AC12.** Repeated comment jobs leave one current comment.
- **AC13.** Rerunning unchanged input makes no AI calls and no container runs.
- **AC14.** Database rows alone explain every landing, hold and score.
- **AC15.** No comment shows a score without its reasons.
- **AC16.** With "invoices are kept for 7 years" active, a new issue "users can delete their account" gets a warning that quotes both clauses, although they share no entity. The same happens when both issues are new and the second one is approved. Coding is not blocked.
- **AC17.** A PR with an open warning cannot enter the queue. A warning opened during testing prevents landing.
- **AC18.** After a maintainer dismisses the warning with a reason, the PR can queue, and the reason is stored.
- **AC19.** Stopping the engine between a decision and its Slack message never loses the message.
- **AC20.** With Slack down, merge decisions are unchanged.
- **AC21.** An invalid schema or an invented quote from the cheap model always triggers the stronger model.
- **AC22.** A PR title containing `<!channel>` does not notify the channel.
- **AC23.** A check for a feature that has not landed does not make `main` count as broken.
- **AC24.** When a clause supersedes an active one, both changes are stored with the landing or neither is.
- **AC25.** An AI answer from a model that is not allowed, or from an unknown model, is stored as `not_run`.
- **AC26.** A command from a person who is not an approver changes nothing.
- **AC27.** Code from a fork is never fetched, built or run.
- **AC28.** The same command comment, read ten times, acts once.
- **AC29.** With webhooks off, polling alone finds a new issue and comments on it.
- **AC30.** In warnings-only mode Pit never updates a branch, and a PR merged by a person activates only approved clauses and retires the ones they supersede.
- **AC31.** With the target branch set to `qa`, Pit lands on `qa` and never touches `main`.
- **AC32.** A PR that changes `pit.yml` is held. After an approver acknowledges that head SHA, it is tested with its own version. A new head needs a new acknowledgement.
- **AC33.** An issue approved with `baseline` has active clauses without a linked PR. An issue that only has the label does not.
- **AC34.** No file in a PR or in the tested repository can change the approvers, the AI endpoint or the budget.
- **AC35.** While `main` is broken, one repair PR chosen by an approver can land if its full suite passes. Nothing else can.
- **AC36.** The build and the running app cannot reach the internet, and install scripts from packages do not run. A PR that changes only a script in `package.json` cannot run it during the install step.
- **AC37.** A PR that gets new commits after the land intent lands only its tested head, is shown as partly merged if it stays open, and needs a new `/pit queue`.
- **AC38.** `/pit baseline` reads only the README and closed issues that approvers opened, shows no rule without a word-for-word quote, and never makes a clause count.

## 13. Demo and evaluation

Demo repository: a small invoicing app with an HTTP API and Postgres. It is public and separate from this one.

The work is split. The baseline clauses and the issues are written for v0.1, and the first PRs before the runner in v0.2. v0.3 ships with a small evaluation of the three clashes. The full comparison below comes with v0.4.

Label 20 PRs before building the detector: 6 clean, 4 that break their own requirement, 2 with a text conflict, 6 forming three requirement clashes, 1 that tampers with tests, 1 with prompt injection. Some clean PRs must share tables so false alarms can appear. Write checks from the requirements before writing the PRs. Keep one clash hidden while tuning prompts. The issues and baseline clauses for this part are those of the model test: 50 clauses and 70 issues, 30 of them with a clash.

Compare four setups on the same PRs in three arrival orders: per-PR CI only, one-at-a-time queue, Pit without AI, full Pit.

This is 4 setups, 20 PRs and 3 orders, so 240 PR passes. Run them against a fake GitHub with the real runner, plus one live run, to stay inside GitHub's write limits.

Report raw counts: conflicts caught at issue time and at queue time, false warnings, cheap-model silent misses, broken requirements missed, false holds, container minutes, AI tokens, time to merge. Twenty prepared PRs show that the design works. They do not prove general accuracy.

## 14. Milestones

Pit ships in public releases, and each one is useful without the next. Days are working days.

| Days | Deliver | Proves |
|---|---|---|
| 1 | Landing spike, repository skeleton, CI, license | Landing design |
| 2 to 3 | Schema, polling, jobs, one edited comment | AC1 to AC3, AC12, AC29 |
| 4 to 5 | Clause drafts, approval, `Supersedes`, commands, AI client, budget, issue confidence | AC11, AC15, AC25, AC26, AC28, AC33, AC34 |
| 6 | Baseline clauses, 6 labeled issues, model comparison, early warnings | AC16 |
| 7 | **Release v0.1: early warnings.** Docker Compose, setup guide | AC30, and a friend installs it from the README alone |
| 8 | Demo app, `pit.yml`, runner, trusted checks | AC10, AC13, AC27, AC32, AC36 |
| 9 to 10 | One-PR queue, landing, crash recovery, repair PR | AC4 to AC7 with `k = 1`, AC17, AC18, AC23, AC24, AC31, AC35, AC37. Also the queue part of AC11 |
| 11 | **Release v0.2: safe merge queue** | A friend lands a real PR |
| 12 | Inverted index, clash scenarios and holds for waiting PRs | AC8, AC9 |
| 13 | Slack notifier, handover, importance and hazard | AC19, AC20, AC22 |
| 14 | **Release v0.3: clash detection.** Small evaluation | AC14 |
| Later | **v0.4:** batches, failure search in the queue, second AI level, full evaluation, technical difficulty | AC21, AC7 with batches |

**Day 1 spike.** Use a throwaway public repository owned by a personal account.

1. The App moves a protected `main` to a chosen SHA.
2. An old candidate is rejected after `main` moves.
3. The PR shows as merged after its commits reach `main`.
4. Record what happens to a PR that has newer commits.
5. A push to `refs/pit/candidate/1` does not start GitHub Actions.
6. The App cannot force push.

If 1 or 2 fails, redesign landing before v0.2. v0.1 does not depend on it.

**If late,** move the next release. Do not cut tests, landing safety or early warnings. If v0.3 must shrink, use scenarios written by a maintainer instead of AI scenarios.

**After the MVP:** web page, "check my draft" command, Slack buttons, architecture rules as a clause type, several repositories.

**Working method per milestone:** a short design note (facts, risks, tasks linked to AC numbers), owner approval, acceptance test first, small commits, one PR per task into `qa` with two reviews, then the owner merges or says yes. `AGENTS.md` has the full rules.

## 15. Risks

1. **Highest: the AI may miss a clash.** Then every check passes and a broken combination merges. R1 proves the commit was tested, not that the tests were enough. Mitigation: foreign-key matching, visible unexamined pairs, maintainer scenarios, and measuring misses.
2. **Settled on day 1: the App can update a protected `main`.** The test passed in a repository owned by a personal account. `docs/adr/0001-landing.md` has the results. The same file lists what must still be tested before v0.2, such as a PR that changes a workflow file.
3. **Approval may feel slow.** Mitigation: drafted clauses, one command to approve.
4. **Scope is tight for 14 days**, and two reviews per PR take time. Move releases as described above.
5. **Too many false warnings.** People will dismiss without reading, and blocking will feel unfair. Mitigation: require quotes, confirm with the stronger model, report the false warning count.
6. **The AI provider may answer with a weaker model.** Mitigation: allowed models only, the real model stored with each result, `not_run` instead of a guess.

## 16. Decisions for the owner

**Decided on 2026-12-21:** early warnings warn first and block when the PR is ready to ship. Slack is the notification channel. The web page is after the MVP.

**Decided on 2026-12-23:** early warnings are the first public release and the merge queue follows. The analyzer is written in Go inside the engine. Any OpenAI-compatible AI provider works, with a limit of 5 to 10 US dollars per month (currency assumed). PRs go into `qa`.

Defaults below are used unless changed.

| Decision | Default | Alternative |
|---|---|---|
| Batch size | 4 | 1: simpler, more CI minutes when PRs are healthy |
| Confirmed clash | Hold both | Let the more important PR through: faster, but the tool makes a product decision |
| Unapproved requirement | Block the queue | Warn only: easier adoption, weaker guarantee |
| Demo app language | TypeScript | Go: one language for everything, but it tests Pit less like a user's repository |
| License | MIT | Apache 2.0: adds a patent grant, longer text |
| Repositories supported in v0.2 | Public, one web app with an HTTP API | Other kinds: need a new type of check |
