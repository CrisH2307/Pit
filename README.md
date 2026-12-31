# Pit

[![Pit: never forget what you agreed on](docs/preview.jpg)](https://get-pit.github.io)

AI tools write code fast, and agreements get lost just as fast. Pit keeps the rules that your team approved and shows them on your pull requests, so everyone keeps building toward the same thing.

**[See Pit in action](https://get-pit.github.io)** · **[Set it up](#set-up)** · **[Read the guide](docs/guide.md)**

## How it works

1. **Write your rules** as a list in a GitHub issue.
2. **Approve them** with one comment. Once a rule is active, an edit of the issue does not change it.
3. **Name the issue** in a pull request, and Pit shows its rules right there, next to your CI/CD checks.

You can also connect an AI model of your choice. Pit can then warn you when a new issue breaks a rule (experimental). Pit runs on your own computer, and only an AI that you connect gets [the text of your issues](docs/guide.md#what-goes-to-the-ai).

## Set up

You need Docker, Git and a GitHub repository that you or your organization owns. It takes about 20 minutes on macOS, Linux, or Windows with WSL.

**1. Start the setup.** Open Docker first, then run:

```sh
git clone https://github.com/CrisH2307/Pit
cd Pit
./setup
```

After about 5 minutes, the terminal shows an address. Open it in your browser and follow the page until the App is installed. It creates your own GitHub App, which [cannot change your code](docs/guide.md#what-pit-can-access). Choose a repository for testing first.

**2. Start Pit.**

```sh
docker compose up -d
docker compose logs -f pit
```

When you see `connected to GitHub`, Pit is running. Press Ctrl+C to close the log.

**3. Approve your first rules.** Open an issue in your repository with this text:

```
## Requirements

- Invoices stay readable for 7 years after their creation.
- A sent invoice cannot be changed.
```

Pit answers in about a minute. Copy the command that ends with `baseline` into a new comment, and your rules are active.

**4. See them on a pull request.** Open a pull request with the number of your issue in its description:

```
Requirement: #1
```

Pit's comment on the pull request then shows the requirement as active. Something not working? See [Solve problems](docs/guide.md#solve-problems) or [open an issue](https://github.com/CrisH2307/Pit/issues).

## Learn more

- [Guide](docs/guide.md): add an AI, commands, settings, updates and removal
- [Privacy](docs/guide.md#what-goes-to-the-ai): what goes to your AI provider
- [Merge queue](docs/merge-queue.md): test each pull request with the newest `main` before it is merged (experimental)
- [Develop](docs/develop.md): build and test Pit yourself

[MIT license](LICENSE)
