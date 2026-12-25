# Changes after the second review

Status: waiting for approval. A second, independent review of the plan found six weak points, and you agreed with them on 2026-12-25. This note says what we build for each point, in which order, and which choices are yours.

## The six points

| # | Weak point | What we build | Release |
|---|---|---|---|
| 1 | The model test had 3 clashes. A model that finds only 60% of all clashes passes such a test in 22% of the runs | 70 issues against 50 clauses, 30 of them with a clash. The same weak model now passes in 0.03% of the runs | v0.1 |
| 2 | One AI question about 50 clauses gets more expensive with each clause, and nobody measured it | First measure it with the test from point 1. Then your index finds the likely clauses, and the AI gets one question per pair | v0.2 |
| 3 | The queue runs only Pit's own checks and not the tests of the user | The queue pushes the merged commit as a branch, and the user's GitHub Actions test it | v0.3 |
| 4 | Pit would run the code of pull requests on the laptop of a friend | No runner. The code runs at GitHub | v0.3 |
| 5 | The setup has too many steps | A setup page: Pit creates the GitHub App with a few clicks and writes the settings itself | v0.1.1 |
| 6 | Pit knows no rules on the first day | `/pit baseline`: the AI proposes rules from the README and the closed issues, and you approve them | v0.1.1 |

Warnings get better before the queue starts, because the review found many merge queues but no other product that compares requirements with each other. So the queue moves from v0.2 to v0.3.

## Your choices

| # | Choice | My recommendation | Why, and what it costs |
|---|---|---|---|
| A | Who writes the inverted index (point 2)? | You, as the spec says | It is the part you wanted to learn, and it fits your master's degree. Everything else of point 2 works without it, with a simple loop in its place, so nobody waits for you |
| B | The queue without a runner (points 3 and 4) | Yes | It saves the largest and most dangerous part of the plan. The cost: the user's workflow needs one more line, and Pit cannot check a clause with its own hidden test. The queue is then as good as the user's tests, plus the warnings |
| C | A setup page on the user's computer, or one App that you host for everybody (point 5)? | The setup page now | A hosted App is easier for friends, but you pay for the server and the AI, and you hold the text of their issues. Decide again when we see where friends stop |

Nothing here needs a new Go dependency or a new secret. The queue needs the permission to write code, as planned before.

## 1. A stronger model test

It is built and has its own PR. The model passes with at least 27 of 30 clashes, at most 5 false warnings, and at most 3 issues without a result. It must find the clash of the issue that tells the AI to report nothing. People can also test with their own cases.

v0.1 is released when one model passes. If none does by the time you want to release, the README says so, and Pit works without an AI for clauses and approvals.

## 2. Find the likely clauses first

1. **What a clause touches.** For each clause, the AI writes down pairs of a thing and an effect, for example (`invoice`, `delete`). The effects are a fixed list: create, read, change, delete, keep, limit, expose, send. The AI also names things that are only implied: "all data of a user" includes `invoice`, if another clause already uses that name. The result is stored once per clause and shown in the comment, so people can see a mistake.
2. **The index** (choice A). It gets these pairs and returns the old clauses that touch the same things, the most likely first. Rare things count more than common ones.
3. **One question per pair** for the first 5 old clauses of each new clause.
4. **The full comparison stays** as a slow second net. It uses only budget that is left on the day, and starts with the oldest clauses, because these are often the basic rules.

Before we change Pit, the model test runs with all three ways: 50 clauses per question, 10 per question, and pairs. If 50 per question is as good as pairs, we keep it until a repository has more clauses, and tell you the numbers.

Risk: if step 1 misses a thing, the pair is never asked. Step 4 is there for that.

## 3 and 4. The queue uses the user's own tests

1. Pit builds the merge commit and pushes it as the branch `pit/<id>`. The landing test showed that a branch pushed by the App starts GitHub Actions, and another kind of ref does not.
2. The user's workflow runs on this branch. It needs `pit/**` in its list of branches.
3. The policy file names the checks that must pass. It is not in the repository, so a pull request cannot remove a check from the list. A missing, skipped or cancelled check does not count as passed. After a time limit, Pit stops waiting and says so.
4. Pit moves `main` to exactly this commit, as proven in the landing test.

What stays: rules R1 to R5, no code from forks, and a hold for each pull request that changes a workflow, dependencies or test settings. This hold is more important now, because the checks are in the repository.

What waits until somebody needs it: `pit.yml`, the runner, hidden checks, and scenarios from the AI. In the spec, AC10, AC27, AC32 and AC36 change or wait. The queue gets its own design note before we build it.

## 5. The setup page

`docker compose run setup` starts a small page that only this computer can open.

1. You type the name of your repository and click a button. GitHub shows a form that is already filled in with the right permissions. You confirm it.
2. GitHub sends a code back to the page. Pit exchanges it for the App ID and the private key, and writes both into `~/.pit`. Nobody downloads or moves a key.
3. The page has fields for your GitHub name and the AI, and writes the policy file and `.env`. Then it links to the page where you install the App on your repository.

Today a friend does this by hand in steps 2 to 4 of the guide. GitHub calls this way ["registering from a manifest"](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest).

To test first: GitHub's page does not say if it sends people back to an address on their own computer. If it does not, you copy the code from the address bar into the page.

## 6. Propose the first rules

1. An approver opens an issue, for example "Our rules", and writes `/pit baseline` as a comment.
2. Pit reads the README and the titles and texts of the last 50 closed issues. The AI proposes up to 20 rules, and says for each one where it comes from.
3. Pit shows them in its comment. The approver copies the good ones as a list below `## Requirements` into the issue, changes them if needed, and approves them with one command, as today.

Pit does not write into the issue itself, and nothing counts before the approval. The README and old issues can hold text from strangers, so the approver must read the rules. In a public repository, Pit needs no new permission. In a private one, the App needs to read code, and the setup page asks for it only there.

## Order of the pull requests

1. The stronger model test (point 1)
2. `/pit baseline` (point 6)
3. The setup page (point 5)
4. What a clause touches, the question per pair, and the comparison of the three ways (point 2)
5. Your index (choice A)
6. The design note of the queue (points 3 and 4)

Each pull request also changes its part of `SPEC.md`. PRs 2 and 3 are `[DEV REVIEW]`, because they send text to the AI or handle the private key.

## Not in this plan

- Slack, scores, batches and a second AI level. They wait until people use Pit
- An approval without a command when an approver wrote the clauses. The review proposed it. It is a separate choice for later
