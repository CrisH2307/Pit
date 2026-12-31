# Days 2 and 3: database, polling, jobs and one comment

Status: waiting for approval. Covers the "2 to 3" row of section 14 in `SPEC.md`: AC1, AC2, AC3, AC12 and AC29.

## Goal

Pit watches one repository. When a person opens an issue or a PR, Pit finds it and keeps exactly one comment on it up to date, even after a crash, a lost event or a restart. The comment has no analysis yet. That starts on day 4.

## What needs approval

| # | Item | Why |
|---|---|---|
| 1 | Two more permissions for the test App: issues and checks (read and write) | Pit cannot comment on an issue without the first. The second is for the check run on day 4, so the App changes only once. The owner changes this in the browser and accepts it for the installation |
| 2 | `pit-spike` stays as the practice repository until v0.1 | We need a real repository for the final run. `Pit` itself is not touched |
| 3 | The first scan is quiet | When Pit starts on a repository with 200 open issues, it records them and posts nothing. It comments only on items that are opened or changed after that. This rule is not in the spec, and the PR that builds it adds it |
| 4 | Two simplifications until day 4: jobs run oldest request first, and Pit does not wait 30 seconds to combine events | Section 6.1 of the spec asks for both. They matter when jobs cost AI money, and the score needs importance and estimates, which do not exist yet |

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
- The refresh job saves the snapshot, the comment request and `done_rev` in one transaction. A crash cannot save the change and forget the comment.
- A GitHub outage or a rate limit is not a failed attempt. The job returns to the queue with a later start time. It never sleeps while it holds a lease.
- After 8 real failures a job stops as `failed` and is logged. Pit tries every failed job again at startup and once per hour, so no update is lost for good.

**Polling**

- Read all issues and PRs, open and closed, that changed since the saved time minus a 2 minute overlap. Read the newest first and read all pages, so an item that changes during the read is not skipped.
- The new saved time is GitHub's own clock from before the first page. It is saved in one transaction with the refresh requests. A crash repeats work and never skips it.
- Compare title, body, state and head SHA, not only the update time.
- Also read all open PRs and compare their head SHAs, because we have not proved that every push changes a PR's update time.
- At startup and once per hour, compare the full list of numbers with the database, because a deleted issue does not appear as a change. A missing item is marked `gone` only after GitHub says so for that item and the repository itself is still readable.
- This is a few requests per minute. An App may send at least 5,000 per hour.

**The quiet first scan.** If a repository has no saved time, the scan is the first one. It writes the snapshots straight from the list and saves the time in the same transaction. A crash before that starts the scan again. Every later difference is a normal change. One exception: an item that already has Pit's own comment gets a comment job in the same transaction, because the database may have been lost while the item changed.

**Webhooks** are off unless a secret is set. The handler checks the signature, then saves the delivery and requests the refresh in one transaction. Polling and webhooks use the same refresh job.

**One comment**

- A hidden marker holds the item and the snapshot number. Pit trusts a marker only in a comment written by its own App, because anybody can copy the text.
- Before it creates a comment, Pit looks for its own marker on GitHub. This repairs a crash between "created on GitHub" and "saved in the database".
- After every create, Pit looks again. If there are two, it keeps the oldest, deletes its own extra one and writes the current text into the one that stays.
- Just before each write, Pit checks that it still holds the lease. A request stops after 10 seconds and a lease lasts 60 seconds.
- About 90 seconds after the last write to an item, a check job reads the comment again. If the text is old or there are two, it repairs them. This covers a slow request from an old worker.
- The database decides which revision is current. If the database was lost, Pit adopts the comment it finds and continues from a higher number.
- Pit's own comment can also change the issue's update time. The refresh then sees the same content and requests nothing, so there is no loop.

**GitHub writes** go one at a time, at least 1 second apart and at most 400 per hour, because GitHub limits new content to 500 per hour. Pit obeys `Retry-After` and the rate limit reset time. Without either, it waits at least 1 minute. No database transaction stays open during a network call.

**Settings:** `DATABASE_URL`, `PIT_APP_ID`, `PIT_PRIVATE_KEY_FILE`, `PIT_REPO`, and optionally `PIT_WEBHOOK_SECRET`. The access token is limited to that one repository. Pit never logs the key, the token or the secret.

## Tests, written first

Tests use a real Postgres and a fake GitHub server. If the database is missing, CI fails instead of skipping the tests.

| AC | Test |
|---|---|
| AC1 | Send one signed delivery 10 times in parallel. There is one delivery row and one job, `wanted_rev` rose by exactly 1, and the job ran once. An eleventh copy after that starts nothing |
| AC2 | Create random changes. Shuffle, drop and repeat the events, some during a running job. The fake GitHub uses real pages, changes items between pages, has a different clock, deletes an issue and fails for a long time. After it recovers, the database equals the fake GitHub. The seed is printed, so a failure can be repeated |
| AC3 | Worker A claims a job and its lease ends. Worker B claims it. A tries to save: nothing changes. B saves |
| AC12 | Run the comment job many times, with a crash after each step. Also run two workers where the old one writes late: it creates a second comment, or it overwrites the new text. After the check job, one comment remains with the newest text. Then empty the database, edit the issue while Pit is stopped, and start Pit: the comment gets the newest text without another edit |
| AC29 | Webhooks are off. A new issue appears, and one poll leads to one comment. With 200 old issues, the first scan posts nothing, also after a crash in the middle |

At the end, a real run on `pit-spike`: open an issue, edit it, restart Pit, and check that there is one comment.

## Pull requests

1. `[DEV REVIEW]` Database, migrations and jobs: AC3.
2. GitHub client, polling, refresh and webhooks: AC1, AC2.
3. The comment, and the real run: AC12, AC29.

Each PR needs the one before it, so they are merged in this order.

## Risks

- **Too many comments annoy people.** The quiet first scan limits this. From day 4, Pit can also stay silent when it has nothing useful to say.
- **Two Pit programs on one repository with separate databases** would both comment. Pit finds the existing comment first, but they could still overwrite each other. The setup guide will say: run one.
- **A lost lease during a GitHub write** can write twice. For up to about 90 seconds an old text or a second comment can be visible. Section 8 of the spec says that this can never happen. GitHub has no "write only if unchanged" for comments, so Pit can only repair it. The PR for the comment corrects that sentence in the spec.

## Not in these days

Clauses, approval, commands, AI, check runs, the policy file, Slack, and any change to a branch.
