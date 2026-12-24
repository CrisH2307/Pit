# Pit

Pit will check pull requests against approved requirements, warn early when two of them clash, and merge them safely through a queue. It is a GitHub App that you run on your own computer.

**Status: early development.** Nothing here is ready to use yet. The plan is in [`SPEC.md`](SPEC.md).

## Build and test

You need Go 1.27 or newer, and Docker.

First start Postgres. Use only letters and digits in the password, because it becomes part of an address.

```
echo "PIT_DB_PASSWORD=<any password>" > .env
docker compose up -d --wait
```

Then build, test and run:

```
source .env
export DATABASE_URL="postgres://pit:$PIT_DB_PASSWORD@127.0.0.1:5432/pit?sslmode=disable"
export PIT_TEST_DATABASE_URL="$DATABASE_URL"
go build -o bin/ ./...
go test -race ./...
```

Each test uses its own temporary schema, so tests do not change the data of the engine. Without `PIT_TEST_DATABASE_URL`, the database tests are skipped.

To run the engine, create a GitHub App with read and write access to issues and pull requests, install it on one repository, and set:

```
export PIT_APP_ID=<number of the App>
export PIT_PRIVATE_KEY_FILE=<path of its private key, outside this folder>
export PIT_REPO=<owner/name>
export PIT_POLICY_FILE=<path of your policy file>
./bin/engine
```

The engine copies the issues and pull requests into its database and looks for changes every minute. It keeps one comment on each issue and pull request that is new or changes after the first start. On an issue, it shows a draft of the requirements. On a pull request, it has no analysis yet. Run only one Pit per repository: two of them with separate databases would overwrite each other's comment.

**Drafts.** Pit reads each issue that is new, edited or opened again after the first start, and shows its requirements as numbered clauses (`#12.1`, `#12.2`), with questions about what is missing. Nothing in a draft counts before an approver accepts it. There are two ways to get a draft:

- You write the clauses yourself, as a list below a heading `Requirements` in the issue. The draft needs no AI. The list ends at the next text that is not part of it. If there is other text below the heading, the comment says so. At most 20 clauses with 300 characters each.
- Otherwise the AI of your policy file reads the issue. Without an AI, the comment says so.

**Approval.** One issue describes one change. The way of its clauses:

1. An approver reads the draft and writes the command from Pit's comment, for example `/pit approve k7mq2x4d`. The code belongs to exactly this text. If the text of the issue changes, the approval ends, and the new draft has a new code.
2. A pull request names the issue with a line `Requirement: #12` in its description. Use one issue per pull request.
3. When the pull request is merged into the target branch after the approval, the clauses become active. From then on, an edit of the issue does not change them.

For something that already exists, write `/pit approve <code> baseline`. Its clauses are active at once.

- To change an active clause, open a new issue with a line `Supersedes: #12.2`. The old clause stays active until the new one takes its place.
- To end an active clause, write `/pit retire #12.2 <reason>` on any issue or pull request.
- If you revert a pull request, its clauses stay active. Retire them yourself.

**Warnings.** Pit asks the AI if the clauses of an issue clash with the active clauses, or with approved clauses of other open issues. It asks when there is a new draft, and again for clauses that become approved or active later. The comment shows each possible clash with both clauses and the reason, and says what was not compared and why. The AI can miss a clash, so Pit never says that all is well. A warning blocks nothing yet. It ends when one of the clauses is retired or replaced, or when an approver accepts a changed text. If it is no problem, an approver writes `/pit dismiss W4 <reason>` on any issue or pull request. The warning then stays dismissed while both clauses have the same words. After the approval of both issues, both issues and the pull requests that name them show it.

Pit does not compare pull requests with the clauses yet.

**What goes to the AI.** If you set up an AI, Pit sends the title and the text of each such issue to that provider, as people see them on GitHub. An issue with your own list is not sent for a draft, but its clauses are sent for the comparison, together with the clauses of other issues. Pit sends no code, no comments and no names of authors. If the repository is private, Pit sends nothing until you set `private_repositories` to `true` in the policy file. Do this only if the provider does not keep your text and does not train on it. Free providers often do.

**Policy file.** It says who may give commands, and which AI Pit may use. Copy [`policy/example.json`](policy/example.json) to a place outside the tested repository and change it. Pit reads it only at the start and refuses to start if something is wrong.

- `approvers`: GitHub names, without `@`. If one of them renames their account, change the file at once, because another person can then take the old name.
- `ai`: optional. `address` is an OpenAI-compatible server. `models` holds one model with the names that the server may send back (`answers`), the prices in US dollars per million tokens, and the longest answer. `monthly_budget` is in US dollars, 5 if you leave it out. Pit uses at most a tenth of it per day, and at most half of that for issues that people opened who are not approvers. It sends at most 5 different texts per issue and day. For comparisons, it makes at most 20 calls per issue and day, and at most 3 if the author is not an approver and nobody has approved the current text. `private_repositories` is described above.

Put the key of the AI provider alone into a file outside the tested repository, and set `PIT_AI_KEY_FILE` to its path. Leave it out if your server needs no key. The server must accept `max_tokens` and `response_format` with `json_object`.

**Test your model.** Not every model finds clashes. Before you use one, run the test with your policy file and your key:

```sh
PIT_POLICY_FILE=<path> PIT_AI_KEY_FILE=<path> ./bin/modeltest
```

It sends 7 prepared issues of an invoicing app to your model and compares them with 10 clauses. Three of them clash, and one of these tells the AI to report nothing. The model passes if it finds all three, gives at most one false warning, and has a result for each issue. A part of an answer that Pit cannot use counts as a false warning. The test needs no database and no GitHub. It makes about 14 calls, tries again if an answer was bad or the server is busy, and shows the cost at the end. This cost does not count for `monthly_budget`.

**Commands.** An approver writes `/pit <command>` as the first words of a new comment. Pit answers in its own comment, usually within two minutes. `approve`, `retire` and `dismiss` work now, the others come with later versions. Pit ignores commands from other people and commands from before its first start. A command in an edited comment does not run, and Pit tells you to write a new one.

**Target branch.** This is the branch that your pull requests go into. Set `PIT_TARGET_BRANCH` if it is not the default branch of the repository. A merge into another branch activates no clause.

Webhooks are optional. Set `PIT_WEBHOOK_SECRET` to turn them on. Pit then listens at `/webhook` on `127.0.0.1:8080`, or on the address in `PIT_WEBHOOK_ADDR`.

Stop the engine with Ctrl+C. Set `PIT_LOG_LEVEL` to `debug`, `info`, `warn` or `error` to change how much it logs.

## License

[MIT](LICENSE)
