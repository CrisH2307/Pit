# Turn the merge queue on

Two pull requests can pass their tests alone and still break `main` together. With the queue, you write `/pit queue` on a pull request. Pit merges it with the newest `main` on a separate branch, your own GitHub Actions test exactly this commit, and Pit moves `main` to it only if they pass.

Without these steps, Pit only warns. Do them after the [normal setup](../README.md#set-up), and first with a repository where mistakes do not matter. It takes about 15 minutes. This guide writes `main` for your target branch.

## Before you start

- **The private key of your App becomes more important.** Today, somebody who steals it can write comments. With the queue, they can change your code on `main`. Keep it only in `~/.pit`.
- Your tests must run with GitHub Actions.
- In a private repository, the two rules of step 3 need GitHub Pro, Team or Enterprise. In a public one, they are free. Do not use the queue without them, because other people could then still change `main` without a test.
- Pull requests from forks cannot enter the queue.
- Each pull request runs your workflows once more before it lands, and GitHub runs them again on `main`. This uses the minutes of your project.
- The queue stops while Pit is off. Nothing is lost. In an emergency, an admin can use GitHub's merge button. Pit then says in its comment that it did not test the result.

## 1. Prepare the workflows

Pit makes a branch like `pit/12-k3m9qa7x2b4c` for each test. Your workflow must run when this branch is pushed:

```yaml
on:
  pull_request:
  push:
    branches: [main, "pit/**"]

permissions:
  contents: read
```

Check these points for each workflow that must pass:

- **No `paths` and no `paths-ignore` at `push`.** The workflow may otherwise not start, and Pit then waits 5 minutes and gives up.
- **Only read permission**, as in the example. The code of a pull request runs here before it is on `main`.
- **`concurrency`**: if you use it, the group must contain `${{ github.ref }}`. Otherwise one run can cancel another one.
- **Jobs with `if:`**: GitHub shows a workflow as passed even if such a job was skipped. Pit cannot see that.

A workflow that **deploys** or uses secrets must not run on `pit/**`. If it has `on: push` without `branches`, it runs on every branch, so add `branches: [main]`.

Bring this change to `main` before you go on. A pull request that is older gets it with the merge.

## 2. Give the App two more permissions

Open [github.com/settings/apps](https://github.com/settings/apps), click **Edit** next to your App, and open **Permissions & events**. If the App belongs to an organization, open **Settings**, **Developer settings**, **GitHub Apps** of the organization instead. Under **Repository permissions**, set:

- **Contents**: **Read and write**
- **Actions**: **Read-only**

Save. GitHub then asks the owner of the repository to accept the new permissions, by email and on the page of the installed App. They work only after that.

Pit does not need the permission **Workflows**. In our test, it could land a small change of an existing workflow without it.

## 3. Protect `main` with two rules

GitHub calls them rulesets. The first one lets only Pit change `main`, and admins only with the merge button of a pull request. The second one stops everybody, also Pit, from deleting `main` or removing commits from it.

They are ready as files. The first one needs the number of your App. In the folder `Pit`, run:

```sh
id=$(sed -n 's/^PIT_APP_ID=//p' .env)
sed "s/\"actor_id\": 0,/\"actor_id\": $id,/" docs/rulesets/only-pit-changes-main.json > ~/.pit/only-pit-changes-main.json
grep Integration ~/.pit/only-pit-changes-main.json
```

The last line must show the number of your App, not 0 and not an empty place.

Then import both files: `~/.pit/only-pit-changes-main.json` and `docs/rulesets/nobody-rewrites-main.json`. For each one, in your repository:

1. Open **Settings**, then **Rules** or **Rulesets** on the left, then **Rulesets**.
2. Open the list at **New ruleset**, and choose **Import a ruleset**. On a Mac, press Cmd+Shift+. in the file window to see the folder `.pit`.
3. Look at the **Bypass list**. For the first rule, it must show your App, and the repository admins only for pull requests. If one is missing, add it. For the second rule, the list must be empty.
4. Click **Create**.

If your pull requests go to another branch than the default branch, change the target of both rules to this branch. It must be the one in `PIT_TARGET_BRANCH`.

If `main` has other rules already, for example "Require a pull request" or "Require status checks", they also apply to Pit. Pit then cannot move `main`, and it pauses the queue and says so. Remove these rules, or add the App to their bypass list.

## 4. Name the workflows

Add `queue` to `~/.pit/policy.json`, next to `approvers`:

```json
"queue": {
  "workflows": ["ci.yml"],
  "timeout_minutes": 60,
  "protected_files": ["package.json", "db/migrations/"]
}
```

- `workflows`: the file names in `.github/workflows` that must pass. All runs of all of them must pass at the first attempt.
- `timeout_minutes`: how long a test may take, from 1 to 1440. 60 if you leave it out.
- `protected_files`: if a pull request changes one of them, an approver must confirm it with a reason. `package.json` is a file in any folder, `db/schema.sql` is one file, and `db/migrations/` is a folder. The folder `.github` is always protected. You can leave this out.

Then restart Pit:

```sh
docker compose restart pit
docker compose logs --since 1m pit
```

## 5. Land the first pull request

1. Open a small pull request that names an approved issue with the line `Requirement: #12`.
2. Pit's comment shows a command with a code. Write it as a new comment, for example `/pit queue k7mq2x4d`. It approves exactly this commit. After a new commit, you need a new command.
3. The comment now says that the pull request is in the queue, and then that the workflows test it. You see their run in the tab **Actions**, on a branch `pit/...`.
4. When they pass, the comment says **Merged by Pit**, and GitHub shows the pull request as merged.

Then check the rule: try to push a commit to `main` directly. GitHub must refuse it, also if you are an admin.

## Commands

| Command | What it does |
|---|---|
| `/pit queue <code>` | Puts this commit into the queue |
| `/pit ack <code> <reason>` | The same, if Pit needs a reason. For example, the pull request has no requirement, or changes a protected file |
| `/pit hold <reason>` | Takes it out of the queue |
| `/pit queue repair` | While `main` is broken: this pull request may land first, if it passes. It must be in the queue already |
| `/pit resume` | Starts a paused queue again |

Only approvers can use them, on the pull request itself. `resume` works on any issue or pull request.

## If something goes wrong

| The comment says | What to do |
|---|---|
| The workflow did not start | Step 1: `pit/**` is missing in `branches`, or the workflow has `paths` |
| The App may have no permission | Step 2: the owner has not accepted the new permissions yet |
| GitHub did not let Pit change the target branch | Step 3: the App is not in the bypass list, or another rule stops it. Then `/pit resume` |
| The target branch fails its own workflows | `main` is broken. Queue the pull request that repairs it, and write `/pit queue repair` on it. If the failure was only an accident, write `/pit resume` |
| The target branch lost commits | Somebody rewrote `main`. Look at what is missing, then `/pit resume` |

## Turn it off

Remove `queue` from the policy file and restart Pit. Then delete the first rule. Otherwise only admins can merge.
