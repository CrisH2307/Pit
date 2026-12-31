# Set up by hand

The script `./setup` does all of this with a page in your browser. These steps are for people who cannot use it, or who want to see each part. They take the place of step 2 of the [guide](../README.md#set-up).

Make the folder for your key and your policy file first. Never put them into a repository.

```sh
mkdir -m 700 ~/.pit
```

**1. Create a GitHub App.** Pit writes its comments as this App. Open [github.com/settings/apps/new](https://github.com/settings/apps/new) and fill in the form. If the repository belongs to an organization, open **Settings**, **Developer settings**, **GitHub Apps** of the organization instead.

- **GitHub App name**: any free name, for example `pit-<your name>`. **Homepage URL**: any address.
- **Webhook**: remove the tick at **Active**. Pit asks GitHub every minute instead.
- **Repository permissions**: **Checks**, **Issues** and **Pull requests**, all **Read and write**. Nothing else.
- **Where can this GitHub App be installed?**: **Only on this account**.

Create it and note the **App ID**. Then click **Generate a private key** at the end of the same page. Your browser downloads a `.pem` file. In WSL, your downloads are in `/mnt/c/Users/<name>/Downloads`. Move the file:

```sh
mv ~/Downloads/<name of the file>.pem ~/.pit/app.pem
chmod 600 ~/.pit/app.pem
```

At last, open **Install App** on the left, and install it on **Only select repositories** with one repository. Begin with one where mistakes do not matter.

**2. Write the policy file.** It says who may approve, and which AI Pit may use.

```sh
cp policy/example.json ~/.pit/policy.json
```

Open `~/.pit/policy.json` and put your GitHub name into `approvers`. Then set your AI: its address, model and prices. The section [Policy file](../README.md#policy-file) explains each value. Without an AI, remove `"ai"` with everything in it, and the comma before it. Pit then accepts clauses that you write yourself, but it finds no clashes.

If the repository is private, Pit sends nothing to the AI until you set `private_repositories` to `true`. Read [What goes to the AI](../README.md#what-goes-to-the-ai) first.

If your AI needs a key, put only the key into the file `~/.pit/ai-key`, and then run `chmod 600 ~/.pit/ai-key`.

**3. Write the settings** into a file `.env` in the folder `Pit`. Put in your App ID and your repository first:

```sh
cat > .env <<END
PIT_DB_PASSWORD=$(openssl rand -hex 16)
PIT_UID=$(id -u)
PIT_CONFIG=$HOME/.pit
PIT_APP_ID=<App ID>
PIT_REPO=<owner/name of your repository>
PIT_AI_KEY_FILE=/config/ai-key
END
chmod 600 .env
```

Leave out the last line of the settings if your AI needs no key, or if you use no AI. If port 5432 is in use on your computer, for example by another Postgres, add the line `PIT_DB_PORT=5433`. The path `/config` is your folder `~/.pit`, as Pit sees it.

Do this only once. To change a setting later, edit `.env`. The database keeps its first password, so a new one locks Pit out.

**4. Build Pit** with `docker compose build`. This takes about 5 minutes. Then go on with step 3 of the guide.
