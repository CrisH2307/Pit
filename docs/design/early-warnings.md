# Early warnings and release v0.1

Status: approved on 2026-12-24. Two details changed while building, and this text has the new version: the groups of clauses and the numbers of warnings. This is the "early warnings" and "Release v0.1" part of section 14 in `SPEC.md`: AC16, and the last part of AC30 (a friend installs Pit from the README alone). It comes after the four PRs of `docs/design/requirements.md` (#12).

## Goal

Somebody opens the issue "Users can delete their account". The active clause `#3.1` says "Invoices are kept for 7 years after creation". Pit's comment on the new issue then shows a warning with both sentences, before anybody writes code.

````
Warning W4: #12.1 may clash with #3.1

```
#12.1  Users can delete their account and all their data
#3.1   Invoices are kept for 7 years after creation

Why (written by AI): Deleting all data of a user also removes their invoices.
```

Compared with 14 active or approved clauses.
Next: change one of the two issues, or an approver writes /pit dismiss W4 <reason>
````

## What needs approval

| # | Item | Why |
|---|---|---|
| 1 | One AI call compares all new clauses with up to 50 old ones. The spec says that Pit asks about each pair | 5 new and 50 old clauses are 250 pairs. One call per pair would use up the budget with a few issues |
| 2 | A warning never closes because the AI does not repeat it. It closes when an old clause retires, when the new issue supersedes the old clause, when a clause is not there any more, or when an approver dismisses it | The answer of an AI can differ between two calls. A warning that disappears by chance is dangerous |
| 3 | New limits: 20 comparison calls per issue and day, but only 3 for an issue from somebody who is not an approver, until an approver accepts it. The money limits per day and month stay the same for everything | Without this, a stranger could use up the budget. Today Pit sends at most 5 different texts of one issue to the AI per day. Comparisons do not count there, so drafts stay possible |
| 4 | The test for models is a small program in this repository, with 7 prepared issues and 10 baseline clauses. A model passes if it finds all 3 clashes and gives at most 1 false warning. You run it once on your Mac with the model that you want to use | The spec allows only tested models. The test needs your AI key or your FreeLLMAPI, and both exist only on your Mac. The full test with 20 PRs from section 13 of the spec comes with the queue |
| 5 | v0.1 has a `Dockerfile`, and `docker compose up` builds and starts Pit together with Postgres. There is no ready image to download | People need only Docker. Publishing an image would need a new secret or a new permission in CI. That can come later |

No new dependency, no new GitHub permission and no new secret. One thing to know: clauses that people write themselves do not go to the AI today. For a comparison, they do. The README will say so. A private repository still needs `private_repositories` in the policy file.

## How it works

```
draft saved, approved, active, or opened again -> compare job
compare job -> one AI call for one group of old clauses -> result saved -> next group
result -> warnings -> comment
"/pit dismiss W4 <reason>" -> dismissed
```

**What is compared**

- The new clauses of an issue are compared with every active clause, and with every approved clause of another open issue. Drafts of other issues are not included.
- Pit compares when a draft is saved, and again when it is approved. The second time finds clashes between two issues that were both drafts at first (AC16). It also compares when a closed issue is opened again, and when clauses become active.
- A clause and the clause that it supersedes are not compared.
- One call has up to 50 old clauses, newest first. Pit remembers each clause that was compared, so after a stop or a new clause it only asks about what is missing.
- One job makes one call and then asks for the next group. A slow model or a restart loses at most one call.
- The search index that finds the most similar clauses first comes in v0.3, and you write it.

**The question to the AI**

- The AI gets only the numbers and the words of the clauses. It has no tools.
- For each clash, it must name both clauses, quote the part of each one that matters, and give one sentence why. It gives at most 10 clashes per call.
- Pit checks each clash. If a clause does not exist or a quote is not in it, word for word, Pit leaves this clash out, keeps the others, and marks the group as "not fully compared".
- The reason comes from the AI, so it is shown in the code block, with at most 300 characters.

**What the comment says**

- How many clauses were compared, which ones were not and why, and up to 10 open warnings. With more, it says how many are missing.
- If clauses were added after the comparison, it says that they are not compared yet, and Pit compares them.
- It never says "no conflict" or "safe", because the AI can miss a clash.
- If a call failed or the budget is empty, it says "Not compared, because ...", and Pit tries again later (AC11). At each start, Pit continues every comparison that is not complete.
- A warning shows on the new issue. After the new clause is approved, it also shows on the older issue and on the PRs of both. A draft shows nothing there, so strangers cannot fill other issues with warnings.
- In v0.1 nothing is blocked. The queue of v0.2 will refuse a PR with an open warning.

**Warnings**

- A warning belongs to the exact words of two clauses in two issues. Its number, for example W4, always means the same two sentences. So nobody can dismiss words that they did not see. If only the position of a clause changes, the warning stays.
- If an edit changes the words of a clause, its warnings stay visible until the new comparison is complete. If the AI finds the clash in the new words, a warning with a new number takes its place. If not, the comment says "W4 was open on the earlier text and was not found again. Check it." This line stays until an approver approves the new text or dismisses W4. So nobody can hide a clash by changing a few words.
- A dismissed warning stays dismissed as long as both clauses have the same words, also if the AI model changes. The reason and the approver are stored.
- If the new issue supersedes the old clause, the warning closes. If somebody removes that line, Pit compares again.
- If an issue is closed, its warnings and its approved clauses do not count until it is opened again. Active clauses always count.

**Money**

- A call after an approval uses the budget of the approver. A call before it uses the budget of the author, as for drafts.

**New tables**

- `warnings`: both clauses, quotes, reason, state, and who dismissed it and why.
- `comparisons`: which clauses were compared, and if the answer was complete. Without it, Pit could not know after a restart what was compared.
- `analyses` gets a column for the kind of call, and `jobs` gets the kind `compare`.

## Tests, written first

| AC | Test |
|---|---|
| AC16 | "Invoices are kept for 7 years after creation" is active. The new issue "Users can delete their account" gets a warning with both quotes. The same happens when both issues are new and the second one is approved. Then both issues show it |
| AC11 | The AI is slow, sends broken JSON, a wrong clause number or a wrong quote, or the budget is empty. The comment says what was not compared and never that all is well |
| AC26, AC28 | Only an approver can dismiss, and the same comment acts once |

Other tests: the AI does not repeat a warning, an edit changes the words or only the position of a clause, a clause is retired or superseded, an issue is closed and opened again, 120 old clauses with a stop in the middle, a stranger who opens many issues, and more than 10 clashes.

The AI in these tests is a fake with fixed answers. Only the program from item 4 shows if a real model finds clashes. One of its issues contains a sentence that tells the AI to report nothing.

## Pull requests

1. Comparison, warnings and the comment. `[DEV REVIEW]`, because it has a migration and sends text from strangers to the AI.
2. `/pit dismiss`, and warnings on the older issue and on linked PRs. `[DEV REVIEW]`, because it has a command permission.
3. The prepared issues and the test program for models.
4. Release v0.1: `Dockerfile`, Compose file and setup guide. After it is merged, you merge `qa` into `main` and set the tag.

## Risks

- **Missed clashes.** The AI can miss a clash, and a text can try to make it do so. The program from item 4 tests both, but 7 issues are a small test. The queue in v0.2 and v0.3 is the second net.
- **False warnings.** With too many of them, people stop reading. If no model passes, I change the question to the AI before the release.
- **Missing baseline.** Pit compares only with clauses that somebody approved. A new user must first write some issues about what already exists and approve them with `/pit approve <code> baseline`. The setup guide starts with that.

## Changes in the spec

The first PR updates section 4.1 of `SPEC.md`: items 1 to 3 above, the retiring of clauses, and closed issues.

## Not in this piece

- The queue, and blocking a PR
- Checks that test a clause
- The search index
- Slack
- A second AI model
