# Requirements: clauses, approval and commands

Status: waiting for approval. This is the "Clause drafts, approval" row of section 14 in `SPEC.md`: AC11 (without the queue part), AC15, AC25, AC26, AC28, AC33, AC34, and the approval part of AC30.

## Goal

A person opens an issue. Within about two minutes, Pit's comment shows the issue as short numbered clauses and asks about what is missing. An approver accepts exactly that text with one command. When a PR for the issue is merged, its clauses become active. The next piece, early warnings, compares new issues with the active clauses.

````
Pit: DRAFT of requirement #12

```
#12.1  A user can delete their own account
#12.2  Deleting an account removes the user's personal data

Question: Should invoices survive account deletion?
```

Confidence   3 of 5 specified (missing: limits, example)

Next: an approver writes  /pit approve k7mq2x9d
````

## What needs approval

| # | Item | Why |
|---|---|---|
| 1 | People can write the clauses themselves. If an issue has a heading `Requirements` with a list below it, Pit takes those lines as they are and does not call the AI | Not in the spec. People can correct a bad draft, it costs nothing, and Pit is useful without an AI key |
| 2 | The policy file is JSON | Go reads JSON without a new dependency. YAML would need one. The cost: JSON has no comments, so the README explains the file |
| 3 | Limits for AI spending: one tenth of the monthly budget per day. People who are not approvers can use at most half of that. One issue gets at most 5 drafts per day | In a public repository, strangers can open many issues and spend the whole monthly budget in one hour |
| 4 | One AI model for now, before the model tests. The tests and the second model, for when the first fails, come in the next piece | The spec allows only tested models. Here the AI can only write drafts, and a person reads each one before it counts. Without this step there is nothing to test |
| 5 | A random code replaces the hash in `/pit approve` | The spec says hash. The writer of an issue can prepare two texts with the same short hash and swap them. A random code, stored with the exact text, has no such trick |
| 6 | When an issue has active clauses, a later edit of that issue cannot be approved. The change needs a new issue with `Supersedes: #12.2` | The spec does not say what happens here. Without this rule, an edit could replace an active clause before any code changed |

No new dependency and no new GitHub permission. The AI key is a new secret on the computer that runs Pit.

Small differences from the spec, which the PRs will write into it: `analyses` is also the cache, so there is no `ai_cache` table. When the budget is empty, Pit waits for the next day and then tries again by itself. A code block replaces the escaping of mentions and links.

## How it works

```
issue changed -> snapshot -> draft job: own list, or AI -> revision (draft) -> comment with clauses and code
"/pit approve <code>"  -> command job -> approved
linked PR merged       -> refresh job -> active, and the superseded clauses retire
```

**Policy file.** `PIT_POLICY_FILE` points to it. It holds the approvers, the AI address, the allowed model with its price and output limit, and the monthly budget. Pit reads it at the start and refuses to start if it is wrong. A change needs a restart. Pit never reads it from the repository (AC34). The AI key is in its own file, `PIT_AI_KEY_FILE`. `PIT_TARGET_BRANCH` names the target branch. Without it, Pit uses the default branch.

**Drafts**

- Pit drafts for each issue whose title or text is new or edited after the first scan. It does not draft for PRs. A closed issue or a ticked checkbox is not an edit.
- While Pit works on a new text, the comment shows "Rechecking" and no code, so nobody approves an old text by mistake.
- The AI gets the title and the text, and nothing else. It has no tools. Its answer must match a fixed form: clauses, questions, and which of actor, trigger, outcome, limits and example are present. Any other answer is dropped.
- Pit repairs nothing by itself in a list that a person wrote. It accepts close headings, and for a probable mistake in the form it shows a corrected text to copy. Making clauses out of plain lines would be wrong for an introduction such as "Never do this:", because it changes what the next lines mean.
- Pit never asks the AI how sure it is. Confidence counts the fields that are present and lists the missing ones (AC15). For clauses that a person wrote, confidence is "Unknown".
- Without an answer, the comment says "not analysed" and why. It never says that the issue is fine (AC11).
- An issue has at most 20 clauses of 300 characters, and at most 20,000 characters of text. Above that, the comment asks to split it.

**Approval**

- The comment shows everything that the approval covers, also a line `Replaces #3.1: <old text>` for each clause that it supersedes.
- Before Pit saves the approval, it reads the issue again and compares the full text. If it changed, the approval is refused and a new draft follows.
- An edit after the approval, but before the clauses are active, makes the approval out of date. The PR comment says so. Only the current revision can become active, so the approver must approve again.
- `/pit approve <code> baseline` makes the clauses active at once. It is for things that already exist. It is also the answer when a PR was merged before the approval. The label `baseline` alone does nothing (AC33).
- `/pit retire #12.2 <reason>` retires an active clause. The reason is stored.

**Links and merges**

- A PR names its issue with a line `Requirement: #12`. Its comment shows the state of that requirement, and Pit updates it when the state changes.
- Pit ignores such lines inside HTML comments, code and quotes. A hidden example in a PR template would otherwise link every PR.
- When Pit first sees that the PR was merged into the target branch, one transaction activates the approved clauses and retires the superseded ones (AC30). The link is fixed at that moment. Later edits of the PR text change nothing, and PRs merged before the first scan activate nothing.
- The first merged PR counts for the whole issue. The README advises one issue per PR.
- A merge into another branch activates nothing. The PR comment says so and names the `baseline` command.
- If an approval and a merge happen at the same moment, one waits for the other. If the merge was first, the comment tells the approver to use `baseline`.

**Commands**

- Each poll also reads the comments that changed. A comment is a command if its first word is `/pit`. Comments from before the first scan are ignored.
- The poll saves each command as waiting, in the same transaction as its own progress. One job per item runs them in order, and saves the effect and the result together. A command therefore acts exactly once, also after a crash (AC28).
- Only approvers can use commands. Pit checks this when the command runs (AC26). It does not answer other people, because strangers could otherwise fill the comment and use up the write limit.
- A command that was already edited when Pit first reads it does not run. An approver sees "this command was edited, write a new one".
- The comment shows the result of the last command. `queue`, `hold`, `resume`, `ack`, `confirm` and `dismiss` get the answer "not in this version yet".

**AI calls**

- Before a call, Pit reserves the highest possible cost in the database. After it, Pit saves the real cost. A crash, a timeout or an answer without a token count costs the full reserved amount.
- The highest cost uses the size of the text in bytes and the output limit from the policy file. A server that ignores the output limit can still cost more. The README says so.
- The same text gets at most 2 calls. If the budget is empty, the job waits until the next day or month (UTC).
- The policy file lists the model names that the provider may send back. Another name, or none, is stored as `not_run` (AC25).
- Results are stored under model, prompt version and input, so an unchanged text needs no new call.
- AI jobs have their own worker. A slow provider therefore does not hold up commands and comments. A call stops after 45 seconds.
- The key is never logged and never stored in the database.

**Text in comments.** Clauses and questions come from the AI or from strangers. Pit shows them inside a code block, where GitHub makes no mentions and no links. Pit removes control characters and makes the fence longer than any fence in the text.

**New tables:** `requirements`, `clauses`, `commands`, `analyses` (also the cache), `budgets`. `snapshots` gets the author and, for a PR, the base branch.

## Tests, written first

| AC | Test |
|---|---|
| AC11 | The AI is slow, sends broken or cut JSON, sends an unknown field, has no key, or the budget is empty. The comment says "not analysed", and no clause exists. The next day the draft follows |
| AC15 | Each confidence line in a comment also lists what is missing |
| AC25 | The answer names another model, or none. It is stored as `not_run` |
| AC26 | A person who is not an approver sends every command. Nothing changes |
| AC28 | The same command is read ten times, also with a crash in the middle. It acts once |
| AC30 | A person merges a PR. Approved clauses become active and superseded ones retire, or neither if the engine stops in between. A draft, an outdated approval or a merge into another branch activates nothing. The fake GitHub sees no write to a branch |
| AC33 | `approve <code> baseline` activates without a PR. The label alone does not |
| AC34 | A policy file in the repository, an issue and a PR try to change approvers, address and budget. Nothing changes |

Other tests: the PR text changes after the merge, two PRs for one issue, an issue that changes between reading and approving, a hidden `Supersedes` line, ten calls at the same time with money left for one, and an issue text full of mentions, links and fences.

## Pull requests

All four are `[DEV REVIEW]`, because they contain migrations, command permissions or text from strangers.

1. Policy file, target branch and reading commands: AC34. The rules of AC26 and AC28, tested with a small command.
2. AI client with the allowed model, budget and stored results: AC25, part of AC11.
3. Drafts and questions in the comment: AC11, AC15.
4. Approval, baseline, supersede, retire and activation: AC26, AC28, AC30, AC33.

## Risks

- **A bad draft looks official.** The word "DRAFT" is at the top, and nothing counts before a person approves it. The next piece measures how good the drafts are, with labeled issues.
- **An issue can contain instructions for the AI.** The AI has no tools, and its answer can only become a draft. The worst result is a wrong draft that an approver must read.
- **A reverted PR leaves its clauses active.** An approver retires them and approves the old ones again in a new issue with `baseline`.
- **The author can edit the link of a merged PR while Pit is off.** Pit then sees only the new link. It can only activate clauses that an approver already approved.
- **Approvers are listed by GitHub name.** If an approver renames their account, somebody else can take the old name. The README says: update the file after a rename.
- **Issue text goes to the AI provider.** The README must say this. Without an AI address in the policy file, Pit sends nothing and uses only `Requirements` lists.

## Not in this piece

Comparing clauses, warnings, model tests, checks for a clause ("not checked" in the spec), check runs, Slack and the queue.
