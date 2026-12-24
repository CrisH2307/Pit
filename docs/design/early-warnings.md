# Early warnings and release v0.1

Status: waiting for approval. This is the "early warnings" and "Release v0.1" part of section 14 in `SPEC.md`: AC16, and the last part of AC30 (a friend installs Pit from the README alone). It comes after the four PRs of `docs/design/requirements.md` (#12).

## Goal

Somebody opens the issue "Users can delete their account". The active clause `#3.1` says "Invoices are kept for 7 years after creation". Pit's comment on the new issue then shows a warning with both sentences, before anybody writes code.

````
Warning W4: #12.1 may clash with #3.1

```
#12.1  Users can delete their account and all their data
#3.1   Invoices are kept for 7 years after creation

Why: Deleting all data of a user also removes their invoices.
```

Compared with 14 active or approved clauses.
Next: change one of the two issues, or an approver writes /pit dismiss W4 <reason>
````

## What needs approval

| # | Item | Why |
|---|---|---|
| 1 | One AI call compares all new clauses with up to 50 old ones. The spec says that Pit asks about each pair | 5 new and 50 old clauses are 250 pairs. One call per pair would use up the budget with a few issues |
| 2 | Pit never closes a warning because the AI does not repeat it. It closes when one of the two clauses changes, retires or is superseded, or when an approver dismisses it. The spec does not mention retiring yet, so I will add it | The answer of an AI can differ between two calls. A warning that disappears by chance is dangerous |
| 3 | New limit: Pit makes at most 20 comparison calls per issue per day. The monthly and daily money limits stay the same for everything | Today Pit sends at most 5 different texts of one issue to the AI per day. If comparisons counted there too, no draft would be possible after a few of them |
| 4 | The test for models is a small program in this repository. It asks a model about 6 prepared issues and 10 baseline clauses and prints how many clashes it missed and how many warnings were false. You run it once on your Mac with the model that you want to use. This is a small start. The full test with 20 PRs from section 13 of the spec comes with the queue | The spec allows only tested models. The test needs your AI key or your FreeLLMAPI, and both exist only on your Mac |
| 5 | v0.1 has a `Dockerfile`, and `docker compose up` builds and starts Pit together with Postgres. There is no ready image to download | People need only Docker. Publishing an image would need a new secret or a new permission in CI. That can come later |

No new dependency, no new GitHub permission and no new secret.

## How it works

```
draft saved, or approved -> compare job -> one AI call per 50 old clauses -> warnings -> comment
clause changed, retired or superseded -> its open warnings close
"/pit dismiss W4 <reason>" -> dismissed
```

**What is compared**

- The new clauses of an issue are compared with every active clause and with every approved clause of other issues that is not active yet. Drafts of other issues are not included.
- Pit compares when a new draft is saved, and again when it is approved. The second time finds clashes between two issues that were both drafts at first (AC16).
- A clause and the clause that it supersedes are not compared.
- With more than 50 old clauses, Pit asks in groups of 50, newest first, until one of the limits is reached (20 calls per issue and day, or the money). The comment then lists the numbers of the clauses that were not compared. The search index that finds the most similar clauses first comes in v0.3, and you write it.
- An issue without clauses is not compared. The comment already says why there are none.

**The question to the AI**

- The AI gets only the numbers and the words of the clauses. It has no tools.
- For each clash, it must name both clauses, quote the part of each one that matters, and give one sentence why. Pit does not use the answer at all if it names a clause that does not exist, or if a quote is not in the clause, word for word.
- The reason comes from the AI, so it is shown in the code block, with at most 300 characters.

**What the comment says**

- The comment shows how many clauses were compared, and the open warnings. It never says "no conflict" or "safe", because the AI can miss a clash.
- If a call failed or the budget is empty: "Not compared, because ...", and Pit tries again later, as for drafts (AC11).
- A linked PR shows the open warnings of its issue. In v0.1 nothing is blocked. The queue of v0.2 will refuse a PR with an open warning.

**Warnings**

- A warning belongs to two exact clauses. It has a number that never changes, for example W4.
- A dismissed warning stays dismissed as long as both clauses have the same words, also if the AI model changes. The reason and the approver are stored.
- After an edit, the comparison runs again. If a clause has new words, its open warnings close as "replaced". If a clause still has the same words, its warnings stay open with the same number.

**New table:** `warnings` with both clauses, quotes, reason, state, and who dismissed it and why. `jobs` gets the kind `compare`.

## Tests, written first

| AC | Test |
|---|---|
| AC16 | "Invoices are kept for 7 years" is active. The new issue "Users can delete their account" gets a warning with both quotes. The same happens when both issues are new and the second one is approved |
| AC11 | The AI is slow, sends broken JSON, a wrong number or a quote that does not exist, or the budget is empty. The comment says "not compared" and never that all is well |
| AC26, AC28 | Only an approver can dismiss, and the same comment acts once |

Other tests: the AI does not repeat a warning, a clause is retired or superseded, an edit keeps one clause and changes another, 120 old clauses with a limit for two calls, and clauses that contain instructions for the AI.

The fake AI in these tests gives fixed answers. Only the program from item 4 shows if a real model finds clashes.

## Pull requests

1. Comparison, warnings and the comment. `[DEV REVIEW]`, because it has a migration and sends text from strangers to the AI.
2. `/pit dismiss`, and warnings on linked PRs. `[DEV REVIEW]`, because it has a command permission.
3. The prepared issues and the test program for models.
4. Release v0.1: `Dockerfile`, Compose file and setup guide. After it is merged, you merge `qa` into `main` and set the tag.

## Risks

- **Missed clashes.** The program from item 4 counts them, but 6 issues are a small test. The queue in v0.2 and v0.3 is the second net.
- **False warnings.** Too many of them, and people stop reading. If the test shows 2 or more false warnings, I will add a second question to the same model before the release. Pit then shows a warning only if both answers agree.
- **Wrong baseline.** Pit compares only with clauses that somebody approved. A new user must first write some issues about what already exists and approve them with `/pit approve <code> baseline`. The setup guide starts with that.

## Not in this piece

- The queue, and blocking a PR
- Checks that test a clause
- The search index
- Slack
- A second AI model
