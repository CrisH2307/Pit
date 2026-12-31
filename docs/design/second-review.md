# Changes after the second review

Status: approved on 2026-12-25. A second, independent review of the plan found six weak points, and you agreed with them on 2026-12-25. This note says what we build for each point, in which order, and which choices are yours.

## The six points

| # | Weak point | What we build | Release |
|---|---|---|---|
| 1 | The model test had 3 clashes. A model that finds only 60% of all clashes passes such a test in 22% of the runs | 70 issues against 50 clauses, 30 of them with a clash. The same weak model now passes in 0.03% of the runs | v0.1 |
| 2 | One AI question about 50 clauses gets more expensive with each clause, and nobody measured it | First measure it with the test from point 1. Then your index finds the likely clauses, and the AI sees only these | v0.2 |
| 3 | The queue runs only Pit's own checks and not the tests of the user | The queue pushes the merged commit as a branch, and the user's GitHub Actions test it | v0.3 |
| 4 | Pit would run the code of pull requests on the laptop of a friend | No runner. The code runs at GitHub | v0.3 |
| 5 | The setup has too many steps | A setup page: Pit creates the GitHub App with a few clicks and writes the settings itself | v0.1.1 |
| 6 | Pit knows no rules on the first day | `/pit baseline`: the AI proposes rules from the README and the closed issues, and you approve them | v0.1.1 |

## Your choices

| # | Choice | My recommendation | Why, and what it costs |
|---|---|---|---|
| A | Who writes the inverted index (point 2)? | You, as the spec says | It is the part you wanted to learn, and it fits your master's degree. Everything else of point 2 works without it, with a simple loop in its place, so nobody waits for you |
| B | The queue without a runner (points 3 and 4) | Yes | It saves the largest and most dangerous part of the plan. The cost: Pit cannot check a clause with its own test, and it cannot prove that two waiting pull requests clash (AC8 and AC9). Until that comes back, only the warnings and the user's own tests can find such a clash. The runs also use Actions minutes of the user |
| C | A setup page on the user's computer, or one App that you host for everybody (point 5)? | The setup page now | A hosted App is easier for friends, but you pay for the server and the AI, and you hold the text of their issues. Decide again when we see where friends stop |
| D | Better warnings in v0.2 and the queue in v0.3, instead of the queue in v0.2 | Yes | The review found many merge queues, but no other product that compares requirements with each other. The cost: people wait longer for the queue |
| E | May `/pit baseline` send the README and old issues to the AI (point 6)? | Yes, but only issues of approvers | Without old issues, the README alone gives few rules. The command is the permission: Pit sends nothing before an approver writes it |

Nothing here needs a new Go dependency or a new secret. The queue needs the permission to write code, as planned before, and a new one to read the runs of GitHub Actions.

## 1. A stronger model test

It is built and has its own PR. The model passes with at least 27 of 30 clashes, at most 5 false warnings, and at most 3 issues without a result. It must find the clash of the issue that tells the AI to report nothing. People can also test with their own cases.

The answers of an AI change, so a model counts as good if it passes at least two of three runs.

v0.1 is released when one model is good. If none is by the time you want to release, the README says so, and Pit works without an AI for clauses and approvals.

## 2. Find the likely clauses first

1. **What a clause touches.** For each clause, the AI writes down pairs of a thing and an effect, for example (`invoice`, `delete`). The effects are a fixed list: create, read, change, delete, keep, limit, expose, send. The AI also names things that are only implied: "all data of a user" includes `invoice`, if another clause already uses that name. The result is stored once per clause and shown in the comment, so people can see a mistake.
2. **The index** (choice A). It gets these pairs and returns the old clauses that touch the same things, the most likely first. Rare things count more than common ones.
3. **One question per new clause**, with its 5 most likely old clauses. An issue with 20 clauses needs at most 20 calls, which is the limit per issue and day in the spec. A stranger has 3 calls, so Pit asks about the most likely pairs first and says what was not compared.
4. **The full comparison stays** as a slow second net. It uses only budget that is left on the day, and starts with the oldest clauses, because these are often the basic rules.

Before we change Pit, the model test runs with 50, 10, 5 and 1 old clauses per question. If 50 is as good as the smaller ones, we keep it until a repository has more clauses, and tell you the numbers.

Risk: if step 1 misses a thing, the pair is never asked. Step 4 is there for that.

## 3 and 4. The queue uses the user's own tests

1. Pit first checks if the pull request must wait for a person: it changes a workflow, dependencies or test settings. Code from a fork never enters the queue. This check happens **before** the push, because the push already runs the code with the secrets of the repository.
2. Pit builds the merge commit and pushes it as the branch `pit/<id>`. The landing test showed that a branch pushed by the App starts GitHub Actions, and another kind of ref does not. Pit deletes the branch at the end.
3. The user's workflow runs on this branch. It needs `pit/**` in its list of branches.
4. The policy file names the workflow files that must pass, for example `ci.yml`. It is not in the repository, so a pull request cannot shorten the list. Pit looks at the run itself: this workflow file, started by a push, on this branch, for this exact commit. The name of a check is not enough, because code in a job can create a check with any name. A missing, skipped or cancelled run does not count as passed. After a time limit, Pit stops waiting and says so.
5. Pit moves `main` to exactly this commit, as proven in the landing test.

The setup guide must tell people two things: give the `GITHUB_TOKEN` of the workflow only read permission, and make sure that a workflow that deploys on each push does not run on `pit/**`.

To test before we build it: can the App land a pull request that changes a workflow? It has no permission for workflows, so GitHub may refuse it. Then a person merges these.

What stays: rules R1 to R5. What waits until somebody needs it: `pit.yml`, the runner, hidden checks, and scenarios for two pull requests. This changes sections 1, 2, 3.3, 4.2, 5, 6.2 and 10 of the spec, and AC8 to AC10, AC13, AC23, AC27, AC32 and AC36. The queue gets its own design note before we build it.

## 5. The setup page

A small script `./setup` starts a page that only this computer can open.

1. You type the name of your repository and click a button. GitHub shows a form that is already filled in with the right permissions. You confirm it.
2. GitHub sends a code back to the page. Pit exchanges it for the App ID and the private key, and writes the key into `~/.pit`. Nobody downloads or moves a key.
3. The page has fields for your GitHub name and the AI, and writes the policy file and `.env`. Then it links to the page where you install the App on your repository, and stops.

Today a friend does this by hand in steps 2 to 4 of the guide. GitHub calls this way ["registering from a manifest"](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest).

The page handles a private key, so it needs these rules:

- The start address holds a random secret, and each code from GitHub must come with a second one that works once. Otherwise another website could make Pit use an App whose key belongs to an attacker.
- It answers only on `127.0.0.1` and refuses requests with another host name.
- Only the owner can read the files that it writes. It never overwrites an existing key.

It is a script and not `docker compose run`, because Compose needs the settings that the page writes, and Pit's container cannot write into `~/.pit`.

To test first: GitHub's page does not say if it sends people back to an address on their own computer. If it does not, you copy the code from the address bar into the page.

## 6. Propose the first rules

1. An approver opens an issue, for example "Our rules", and writes `/pit baseline` as a comment.
2. Pit reads the README and the last 50 closed issues that an approver opened. Pull requests and issues of other people are left out, so that a stranger cannot slip in a rule. The AI proposes up to 20 rules. For each one it must quote the sentence that it comes from, and Pit drops a rule if the quote is not there, word for word.
3. Pit shows the rules with their sources in its comment. The approver copies the good ones as a list below `## Requirements` into the issue, changes them if needed, and approves them with one command, as today.

Pit does not write into the issue itself, and nothing counts before the approval. The daily and monthly budget apply, and long texts are cut. For a private repository, `private_repositories` must be on, and the App needs the permission to read code. The setup page asks for it only there. A public repository needs no new permission. The section "What goes to the AI" in the README will name both sources.

## Order of the pull requests

1. The stronger model test (point 1)
2. `/pit baseline` (point 6)
3. The setup page (point 5)
4. What a clause touches, the smaller questions, and the measurement (point 2)
5. Your index (choice A)
6. The design note of the queue (points 3 and 4)

Each pull request also changes its part of `SPEC.md`. PRs 2 and 3 are `[DEV REVIEW]`, because they send text to the AI or handle the private key.

## Not in this plan

- Slack, scores, batches and a second AI level. They wait until people use Pit
- An approval without a command when an approver wrote the clauses. The review proposed it. It is a separate choice for later
