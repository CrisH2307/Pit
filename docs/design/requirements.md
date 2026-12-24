# Requirements: clauses, approval and commands

Status: waiting for approval. This is the "Clause drafts, approval" row of section 14 in `SPEC.md`: AC11 (without the queue part), AC15, AC25, AC26, AC28, AC33, AC34, and the approval part of AC30.

## Goal

A person opens an issue. Within about two minutes, Pit's comment shows the issue as short numbered clauses and asks about what is missing. An approver accepts exactly that text with one command. When a PR for the issue is merged, its clauses become active. Early warnings, the next piece, compare new issues with these active clauses.

```
Pit: DRAFT of requirement #12

#12.1  A user can delete their own account
#12.2  Deleting an account removes the user's personal data

Confidence   3 of 5 specified (missing: limits, example)
Question     Should invoices survive account deletion?

Next: an approver writes  /pit approve 9f2c41d07be35a18
```

## What needs approval

| # | Item | Why |
|---|---|---|
| 1 | People can write the clauses themselves. If an issue has a heading `Requirements` with a list below it, Pit takes those lines as they are and does not call the AI | This is not in the spec. It lets people correct a bad draft, costs nothing, and makes Pit useful without an AI key |
| 2 | The policy file is JSON | Go reads JSON without a new dependency. YAML would need one. The cost: JSON has no comments, so the explanation is in the README |
| 3 | An approval after the merge counts at once | The spec only covers "approve first, merge later". If the linked PR is already in the target branch, the clauses become active when the approver accepts them |
| 4 | At most one tenth of the monthly AI budget per day | In a public repository, strangers can open many issues. Without this limit they could use up the whole month in one hour |

No new dependency, permission or secret on GitHub. The AI key is a new setting on the computer that runs Pit.

## How it works

```
issue changed -> snapshot -> draft job: own list, or AI -> requirement revision (draft)
                                                        -> comment with clauses and hash
comment "/pit approve <hash>" -> command job -> approved
linked PR merged by a person  -> refresh job -> active, superseded clauses retire
```

**Policy file.** `PIT_POLICY_FILE` points to it. It holds the approvers, the AI address, the allowed models with their prices, and the monthly budget. Pit reads it once at the start and refuses to start if it is wrong. It is never read from the repository (AC34). A second setting, `PIT_TARGET_BRANCH`, names the branch that counts as merged. Without it, Pit uses the default branch.

**Drafts**

- Pit drafts for each open issue that is new or edited after the first scan. It does not draft for PRs.
- The AI gets the title and the text of the issue, no tools and no other data. Its answer must match a fixed JSON form: clauses, questions, and which of actor, trigger, outcome, limits and example are present. An answer that does not match is dropped.
- The AI is never asked how sure it is. Confidence counts the fields that are present, and names the missing ones (AC15).
- If there is no answer, the comment says "not analysed" and why. It never says that the issue is fine (AC11).
- An issue that is longer than 20,000 characters is not sent. The comment asks for a shorter text or a `Requirements` list.

**Approval**

- The hash covers the issue title, the issue text, the clauses and the `Supersedes` lines. It has 16 characters, so nobody can build a second text with the same hash.
- Just before the approval is saved, Pit reads the issue again. If the text changed, the approval is refused, and the comment shows the new hash.
- An edit creates a new draft. The approved revision stays as it was, and it is no longer the current one.
- `/pit approve <hash> baseline` makes the clauses active at once, for things that already exist. The label `baseline` alone does nothing (AC33).
- `/pit retire #12.2 <reason>` retires an active clause.

**Links and merges**

- A PR names its issue with a line `Requirement: #12`. The PR's comment shows the state of that requirement.
- When Pit sees that the PR was merged into the target branch, one transaction activates the approved revision and retires what it supersedes. A draft never becomes active (AC30).
- A merge into another branch changes nothing.

**Commands**

- Each poll also reads the comments that changed since the last one. A comment is a command if its first line starts with `/pit`. Comments from before the first scan are ignored.
- The comment ID is the key in the table, so a command acts once, even if Pit reads it ten times or crashes in the middle (AC28).
- Only approvers may use commands. Pit checks this when the command runs (AC26). A comment that was edited is ignored, because the text could have changed after somebody else read it.
- Pit's one comment shows the last command and its result, also when it was refused. Pit does not write a second comment.
- `queue`, `hold`, `resume`, `ack`, `confirm` and `dismiss` get the answer "not in this version yet".

**AI calls**

- Pit calls any OpenAI-compatible address. The policy file names each allowed model, the names accepted in the answer, and the price.
- Before a call, Pit reserves the highest possible cost in the database. After it, Pit saves the real cost. If the engine crashes in between, the reserved amount counts as spent, so the budget can never be passed.
- The answer must come from an allowed model. Otherwise the result is `not_run` (AC25).
- A call stops after 45 seconds. A job has only 50 seconds, so the second model is tried in the next run of the job, not in the same one.
- Results are stored under model, prompt version and input hash. The same text never costs twice.
- The key is never logged and never stored in the database.

**Text in comments.** Clauses and questions come from the AI or from strangers. Pit escapes them, so they cannot mention people, make links, hide text or copy Pit's marker.

**New tables:** `requirements`, `clauses`, `commands`, `analyses`, `budgets`. `snapshots` also gets the base branch of a PR.

## Tests, written first

| AC | Test |
|---|---|
| AC11 | The AI is slow, sends broken JSON, sends an unknown field, or the budget is empty. The comment says "not analysed", and no clause exists |
| AC15 | Each confidence line in a comment also names what is missing |
| AC25 | The answer names another model, or none. It is stored as `not_run` |
| AC26 | A person who is not an approver sends every command. Nothing changes except the line about the refusal |
| AC28 | The same command is read ten times, also with a crash in the middle. It acts once |
| AC30 | A person merges a PR. Approved clauses become active and superseded ones retire. A draft, or a merge into another branch, activates nothing. The fake GitHub sees no write to a branch |
| AC33 | `approve <hash> baseline` activates without a PR. The label alone does not |
| AC34 | A policy file inside the repository, an issue and a PR try to change approvers, address and budget. Nothing changes |

Other tests: the issue changes between reading and approving, ten calls run at the same time with money left for one, and an issue text full of mentions, links and a copied marker.

## Pull requests

1. Policy file, target branch and commands: AC26, AC28, AC34.
2. AI client with allowed models, budget and stored results: AC25, part of AC11.
3. Clause drafts and questions in the comment: AC11, AC15.
4. `[DEV REVIEW]` Approval, baseline, supersede, retire and activation by a merge: AC30, AC33.

## Risks

- **A bad draft looks official.** The word "DRAFT" is at the top, and nothing counts before a person approves it. How good the drafts are is measured in the next piece, with labeled issues.
- **An issue can contain instructions for the AI.** The AI has no tools, and its answer can only become a draft. The worst result is a wrong draft that an approver must read.
- **Approvers are listed by GitHub name.** If an approver renames their account, somebody else can take the old name. The setup guide will say: update the file after a rename.
- **Issue text goes to the AI provider.** The README must say this. Without an AI address in the policy file, Pit sends nothing and uses only `Requirements` lists.

## Not in this piece

Comparing clauses, warnings, model tests, check runs, Slack and the queue.
