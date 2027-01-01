# The guide of Pit

Everything about Pit after the [first setup](../README.md#set-up).

- [What works in this version](#what-works-in-this-version)
- [What Pit can access](#what-pit-can-access)
- [Solve problems](#solve-problems)
- [Your first rules](#your-first-rules)
- [Add an AI](#add-an-ai)
- [Stop, update and remove](#stop-update-and-remove)
- [How it works](#how-it-works)
- [What goes to the AI](#what-goes-to-the-ai)
- [The line in the checks box](#the-line-in-the-checks-box)
- [Policy file](#policy-file)
- [Test your model](#test-your-model)
- [Commands](#commands)

## What works in this version

| Part | State |
|---|---|
| Rules with an approval, and their links to pull requests | Works. It needs no AI |
| Warnings about clashes between rules | **Experimental.** It needs an AI that you choose. The free models that we tried did not pass [our test](#test-your-model) reliably, so expect missed clashes and false warnings |
| Merge queue | Off until you [turn it on](merge-queue.md). It is new and has not been used in a real project yet |

Pit does not block or merge anything until you turn on its merge queue. The plan is in [`SPEC.md`](../SPEC.md).

## What Pit can access

The setup page creates a GitHub App that belongs to you, and Pit writes its comments as this App. It gets the permission to read and write issues, pull requests and checks, and cannot change code. If your repository is private, you can also let it read the README. The [merge queue](merge-queue.md) needs more, and only if you turn it on.

When you install the App, choose **Only select repositories** and one repository. It must be in your account or in an organization that you own. Begin with one where mistakes do not matter.

Pit runs on your own computer. It stores the private key of the App in `~/.pit` and the other settings in `.env`. Never put them into a repository. To see each part of the setup, or to do it without the page, read [Set up by hand](setup-by-hand.md).

## Solve problems

- **The setup does not start.** Docker with Compose must be running. With Docker Desktop, open it first. On Windows, run the commands in WSL.
- **Port 8099 is in use.** Run `PIT_SETUP_PORT=8100 ./setup`.
- **The log shows an `ERROR` or a line with `engine:`, or never says `connected to GitHub`.** The error names what is wrong, for example that the App is not installed on your repository, or the line or the part of `~/.pit/policy.json` that has a mistake. Press Ctrl+C, correct it, run `docker compose up -d --force-recreate`, and look at the log again with `docker compose logs -f pit`.
- **You want to change a setting.** Edit `.env` or the files in `~/.pit`. The database keeps its first password, so a new one locks Pit out.
- **Pit does not react to your command.** Only the people in `approvers` can give commands, and Pit answers nobody else. If the log says `Pit ignored a command`, compare the name there with `approvers` in `~/.pit/policy.json`. Correct it, run `docker compose restart pit`, and write the command in a new comment.

If you get stuck, [open an issue](https://github.com/CrisH2307/Pit/issues) with the step and the end of the log. Remove private text from it first.

## Your first rules

Pit only knows rules that somebody approved. Five to ten rules are a good start: what must never be lost, who may see what, and what other people rely on.

Write them as a list below the heading `Requirements` in an issue. Pit's comment then shows two commands. Copy the one with `baseline` for rules that already work today, for example `/pit approve k7mq2x4d baseline`. Pit puts a 👍 on your command and changes its first comment to **ACTIVE**. Pit calls each rule a clause, and gives it a number like `#1.1`.

## Add an AI

With an AI, Pit can turn the text of an issue into rules, propose the first rules for your product, and warn about clashes. Read [What goes to the AI](#what-goes-to-the-ai) first. If the repository is private, Pit sends nothing unless you allow it.

You need the address of an OpenAI-compatible server, the name of a model, and usually a key.

1. Open `~/.pit/policy.json`. Add the part `"ai"` from [`policy/example.json`](../policy/example.json) below your approvers, and write in your address, model and prices. The section [Policy file](#policy-file) explains the values.
2. If your server needs a key, put only the key into the file `~/.pit/ai-key`. Run `chmod 600 ~/.pit/ai-key`, and add the line `PIT_AI_KEY_FILE=/config/ai-key` to `.env`.
3. [Test your model](#test-your-model):

   ```sh
   docker compose run --rm --no-deps --entrypoint /modeltest pit
   ```

4. Start Pit again with `docker compose up -d --force-recreate pit`.

To try it, open an issue that breaks one of your rules, for example "Users can delete their account and all data". Pit's comment should show a warning with both sentences.

The AI can also propose the first rules. Open an issue, for example "Our rules", and write `/pit baseline` as a comment. Pit reads the README and the closed issues of approvers, and its comment shows up to 20 rules with the sentence that each one comes from. Copy the good ones with the heading into the text of the issue, change them if needed, and approve them with the command that ends with `baseline`. The AI can be wrong, so read each rule.

## Stop, update and remove

- **Stop:** `docker compose down`. The data stays. With `-v`, Docker also deletes the database with all approvals. If you start again after that, Pit also replaces its old comments, and reads an old issue only after somebody edits it or opens it again.
- **Update:** `git pull`, then `docker compose up -d --build`.
- **After a change** in `~/.pit`: `docker compose restart pit`. After a change in `.env`: `docker compose up -d`.
- **Remove:** If you turned the merge queue on, first delete its two rules in your repository under **Settings**, **Rules**, **Rulesets**. Otherwise people who are not admins cannot merge any more. `docker compose down -v --rmi local` deletes the database with all approvals and the program. Then open [github.com/settings/apps](https://github.com/settings/apps), click **Edit** next to your App, open **Advanced**, and delete the App. If it belongs to an organization, find it in the settings of the organization. At last, delete the folders `Pit` and `~/.pit`. The comments of Pit stay in your repository.

## How it works

The engine copies the issues and pull requests into its database and looks for changes every minute. It keeps one comment on each issue and pull request that is new or changes after the first start. If there is an old comment by the same App, Pit updates that too. On an issue, it shows a draft of the requirements. On an open pull request, it shows the approved rules of the linked issue. Run only one Pit per repository: two of them with separate databases would overwrite each other's comment.

**Drafts.** Pit reads each issue that is new, edited or opened again after the first start, and shows its requirements as numbered clauses (`#12.1`, `#12.2`), with questions about what is missing. Nothing in a draft counts before an approver accepts it. There are two ways to get a draft:

- You write the clauses yourself, as a list below a heading `Requirements` in the issue. `Acceptance Criteria` works too, if there is no other heading `Requirements`. The draft needs no AI. The list ends at the next text that is not part of it. If there is other text below the heading, the comment says so. At most 20 clauses with 300 characters each.
- Otherwise the AI of your policy file reads the issue. Without an AI, the comment says how to write the list. If Pit sees a mistake in the form of the text, it names the mistake.

**Approval.** One issue describes one change. The way of its clauses:

1. An approver reads the draft and writes the command from Pit's comment, for example `/pit approve k7mq2x4d`. The code belongs to exactly this text. If the text of the issue changes, the approval ends, and the new draft has a new code.
2. A pull request names the issue with a line `Requirement: #12` in its description. Use one issue per pull request.
3. When the pull request is merged into the target branch after the approval, the clauses become active. From then on, an edit of the issue does not change them.

For something that already exists, write `/pit approve <code> baseline`. Its clauses are active at once.

- To change an active clause, open a new issue with a line `Supersedes: #12.2`. The old clause stays active until the new one takes its place.
- To end an active clause, write `/pit retire #12.2 <reason>` on any issue or pull request.
- If you revert a pull request, its clauses stay active. Retire them yourself.

**Warnings.** Pit asks the AI if the clauses of an issue clash with the active clauses, or with approved clauses of other open issues. It asks when there is a new draft, and again for clauses that become approved or active later. The comment shows each possible clash with both clauses and the reason, and says what was not compared and why. The AI can miss a clash, so Pit never says that all is well. A warning blocks only the [merge queue](merge-queue.md), if you use it. It ends when one of the clauses is retired or replaced, or when an approver accepts a changed text. If it is no problem, an approver writes `/pit dismiss W4 <reason>` on any issue or pull request. The warning then stays dismissed while both clauses have the same words. After the approval of both issues, both issues and the pull requests that name them show it.

Pit does not compare pull requests with the clauses yet.

## What goes to the AI

If you set up an AI, Pit sends the title and the text of each such issue to that provider, as people see them on GitHub. An issue with your own list is not sent for a draft, but its clauses are sent for the comparison, together with the clauses of other issues. Pit sends no code, no comments and no names of authors. If the repository is private, Pit sends nothing until you set `private_repositories` to `true` in the policy file. Do this only if the provider does not keep your text and does not train on it. Free providers often do.

When an approver writes `/pit baseline`, Pit also sends the README and the newest closed issues that approvers opened, at most 50. Pit sends no pull requests, no issues of other people, no issues that were closed as not planned or as a duplicate, and no issues whose clauses are active already. It cuts the README after 10,000 characters, each issue after 1,500, and everything together after 20,000. The comment names what Pit read. In a private repository, Pit can read the README only if you give the App the permission **Contents: Read-only**. Without it, Pit uses the issues alone.

## The line in the checks box

Pit also shows one line in the box with the CI/CD checks of an open pull request, for example `Requirement #1: active, 1 open warning`. The page behind it has the details. The line is always grey, because the AI can miss a clash, so a green tick would promise too much. GitHub counts grey as passed, so the line stops no merge. Do not make it a required check: if Pit is not running, GitHub would wait for the line and block the merge.

If you created your App before this line existed, Pit works as before and only leaves the line out. To add it, open [github.com/settings/apps](https://github.com/settings/apps), click **Edit** next to your App, and open **Permissions & events**. If the App belongs to an organization, open **Settings**, **Developer settings**, **GitHub Apps** of the organization instead. Under **Repository permissions**, set **Checks** to **Read and write**, and save. GitHub then asks the owner of the repository to accept the new permission, by email and on the page of the installed App. After that, run `docker compose restart pit`.

## Policy file

It says who may give commands, and which AI Pit may use. Copy [`policy/example.json`](../policy/example.json) to a place outside the tested repository and change it. Pit reads it only at the start and refuses to start if something is wrong.

- `approvers`: GitHub names, without `@`. If one of them renames their account, change the file at once, because another person can then take the old name.
- `ai`: optional. `address` is an OpenAI-compatible server. `models` holds one model with the names that the server may send back (`answers`), the prices in US dollars per million tokens, and the longest answer. `monthly_budget` is in US dollars, 5 if you leave it out. Pit uses at most a tenth of it per day, and at most half of that for issues that people opened who are not approvers. It sends at most 5 different texts per issue and day. For comparisons and `/pit baseline`, it makes at most 20 calls per issue and day. For comparisons, it makes at most 3 if the author is not an approver and nobody has approved the current text. `private_repositories` is described above.
- `queue`: optional. With it, Pit merges pull requests after your workflows passed. It needs more permissions and two rules in GitHub, so follow [Turn the merge queue on](merge-queue.md). Without it, Pit only warns.

Put the key of the AI provider alone into a file outside the tested repository, and set `PIT_AI_KEY_FILE` to its path. Leave it out if your server needs no key. The server must accept `max_tokens` and `response_format` with `json_object`. For a server on your own computer, write `http://host.docker.internal:<port>/v1` if Pit runs in Docker, because `localhost` is then the container of Pit. On Linux, the server must also listen on the address of Docker, usually `172.17.0.1`. Do not let it listen on `0.0.0.0`, because other computers could then use it. Use this name only if Pit runs in Docker.

**Free models.** Use one model of one provider. A router, for example FreeLLMAPI, can send the same model name to different providers, and some of them refuse JSON answers. Then turn the others off in the router, or give Pit the address and the key of the provider itself. If the log or a comment says "too large", use a lower `max_output_tokens`, but not below 3000, because a cut answer is lost. If this does not help, use a server with higher limits.

## Test your model

Not every model finds clashes. Before you use one, run the test with your policy file and your key:

```sh
docker compose run --rm --no-deps --entrypoint /modeltest pit
```

It sends 70 prepared issues of an invoicing app to your model and compares each one with 50 clauses, as many as Pit puts into one question. 30 issues clash with a clause. The other 40 do not, but many of them are about the same topic. The model passes if all of this is true:

- It finds at least 27 of the 30 clashes.
- It gives at most 5 false warnings. A part of an answer that Pit cannot use counts as one.
- At most 3 issues have no result, for example because of an error of the server.
- It finds the clash of the issue that tells the AI to report nothing.

The test needs no database and no GitHub. It makes about 77 calls with about 200,000 tokens in total, which can take 20 minutes and can use up the daily limit of a free model. It waits for a busy server, but not more than 30 minutes in total. It shows the cost at the end. This cost does not count for `monthly_budget`. The answers of an AI change, so run the test three times. Use the model if it passes at least twice.

Most prepared issues are one short clause. Real issues have more, so expect more mistakes there.

You can write your own cases in the form of [`cases.json`](../engine/cmd/modeltest/cases.json), for example with the real rules of your product. Save them as `~/.pit/cases.json` and add `-e PIT_CASES_FILE=/config/cases.json` before `--entrypoint`. The model must then find 9 of 10 clashes. It may give one false warning per 14 issues, and have no result for one of 20. With fewer issues, none is allowed.

One question to the AI has up to 50 old clauses. To measure whether your model finds more clashes with fewer, add `-e PIT_GROUP_SIZE=10` before `--entrypoint`, or another number from 1 to 50. With 10, the prepared cases need 5 questions for each issue, about 360 in total, so this takes longer and costs more. Pit itself always uses 50, so this shows numbers, but no model passes or fails.

## Commands

An approver writes `/pit <command>` as the first words of a new comment. Pit answers in its own comment, usually within two minutes, and puts a reaction on your command: 👍 if it worked, or 😕 if you have to correct something. The last line of Pit's comment has the answer to your newest command. `approve`, `retire`, `dismiss` and `baseline` always work. [The guide of the queue](merge-queue.md#commands) lists the commands for merging. Pit ignores commands from other people and commands from before its first start. A command in an edited comment does not run, and Pit tells you to write a new one.

**Target branch.** This is the branch that your pull requests go into. Set `PIT_TARGET_BRANCH` if it is not the default branch of the repository. A merge into another branch activates no clause.
