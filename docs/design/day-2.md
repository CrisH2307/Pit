# Days 2 and 3: database, polling, jobs and one comment

Status: waiting for approval. Covers the "2 to 3" row of section 14 in `SPEC.md`: AC1, AC2, AC3, AC12 and AC29.

## Goal

Pit watches one repository. When a person opens an issue or a PR, Pit finds it and keeps exactly one comment on it up to date, even after a crash, a lost event or a restart. The comment has no analysis yet. That starts on day 4.

## What needs approval

| # | Item | Why |
|---|---|---|
| 1 | Two more permissions for the test App: issues and checks (read and write) | Pit cannot comment on an issue without the first. The second is for the check run on day 4, so the App changes only once |
| 2 | `pit-spike` stays as the practice repository until v0.1 | We need a real repository for the final run. `Pit` itself is not touched |
| 3 | The first scan is quiet | When Pit starts on a repository with 200 open issues, it records them and posts nothing. It comments only on items that are opened or changed after that. This rule is not in the spec, and the PR that builds it adds it |

No new dependency: `pgx` was approved on day 1. Migrations use about 50 lines of our own code instead of a library. CI gets a Postgres service, as the day 1 note said.

## How it works

```
every 60 s:  poll GitHub -> compare with the database -> request a refresh for each difference
refresh job: fetch the item -> save a snapshot -> if it changed, request a comment
comment job: find Pit's comment -> create or edit it
```

**Tables now:** `repos`, `work_items`, `snapshots`, `jobs`, `deliveries`, `comments`. The others from section 7 come with the feature that uses them.

**Jobs**

- One row per job type and item, and it is reused. Ten requests therefore cannot create ten jobs (AC1).
- A request raises `wanted_rev`. A worker remembers which revision it started with. If `wanted_rev` grew while it worked, the job goes back to `pending`.
- A claim uses `FOR UPDATE SKIP LOCKED`, sets a lease from database time and raises the fencing token.
- Every save checks the token in the same transaction. A worker with an old token saves nothing (AC3).
- A failed job waits longer after each attempt. After 8 attempts it stops as `failed` and is logged. The next change to the item starts it again.
- Jobs run oldest first for now. The score from section 6.1 needs importance and estimates, which do not exist yet.

**Polling**

- Read issues and PRs changed since the saved time, minus a 2 minute overlap. Also read all open PRs and compare their head SHAs, because we have not proved that every push changes a PR's update time.
- The new saved time and the refresh requests go into one transaction. A crash repeats work and never skips it.
- An item that no longer exists is marked `gone`.
- This is a few requests per minute. An App may send at least 5,000 per hour.

**Webhooks** are off unless a secret is set. The handler checks the signature, then saves the delivery and requests the refresh in one transaction. Polling and webhooks use the same refresh job.

**One comment**

- A hidden marker holds the item and the revision. Pit trusts a marker only in a comment written by its own App, because anybody can copy the text.
- Before it creates a comment, Pit looks for its own marker on GitHub. This repairs a crash between "created on GitHub" and "saved in the database".
- After it creates one, Pit looks again. If there are two, it keeps the oldest and deletes its own extra one.
- Pit never replaces a comment that has a newer revision.
- Pit's own comment also changes the issue. The refresh then sees the same content and requests nothing, so there is no loop.

**GitHub writes** go one at a time, at least 1 second apart, and obey `Retry-After`. No database transaction stays open during a network call.

**Settings:** `DATABASE_URL`, `PIT_APP_ID`, `PIT_PRIVATE_KEY_FILE`, `PIT_REPO`, and optionally `PIT_WEBHOOK_SECRET`. The access token is limited to that one repository. Pit never logs the key, the token or the secret.

## Tests, written first

Tests use a real Postgres and a fake GitHub server. If the database is missing, CI fails instead of skipping the tests.

| AC | Test |
|---|---|
| AC1 | Send one signed delivery 10 times in parallel. There is one delivery row and one refresh job |
| AC2 | Create random changes. Shuffle, drop and repeat the events, some during a running job. After polling, the database equals the fake GitHub. The seed is printed, so a failure can be repeated |
| AC3 | Worker A claims a job and its lease ends. Worker B claims it. A tries to save: nothing changes. B saves |
| AC12 | Run the comment job many times, also with a crash right after GitHub created the comment. One comment remains, with the newest revision |
| AC29 | Webhooks are off. A new issue appears, and one poll leads to one comment |

At the end, a real run on `pit-spike`: open an issue, edit it, restart Pit, and check that there is one comment.

## Pull requests

1. `[DEV REVIEW]` Database, migrations and jobs: AC3.
2. GitHub client, polling, refresh and webhooks: AC1, AC2.
3. The comment, and the real run: AC12, AC29.

Each PR needs the one before it, so they are merged in this order.

## Risks

- **Too many comments annoy people.** The quiet first scan limits this. From day 4, Pit can also stay silent when it has nothing useful to say.
- **Two Pit programs on one repository with separate databases** would both comment. Pit finds the existing comment first, but they could still overwrite each other. The setup guide will say: run one.
- **A lost lease during a GitHub write** can write twice. Pit repairs this on the next look, but it cannot prevent it, because GitHub has no "write only if unchanged" for comments.

## Not in these days

Clauses, approval, commands, AI, check runs, the policy file, Slack, and any change to a branch.
