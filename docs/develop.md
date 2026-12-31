# Develop Pit

You need Go 1.27 or newer, and Docker.

First start Postgres. If you have no `.env` file yet, the first line writes one. Use only letters and digits in the password, because it becomes part of an address. If the file has the line `PIT_DB_PORT=0`, change it to a free port, for example 5432.

```
echo "PIT_DB_PASSWORD=<any password>" > .env
docker compose up -d --wait postgres
```

Then build and test:

```
source .env
export DATABASE_URL="postgres://pit:$PIT_DB_PASSWORD@127.0.0.1:${PIT_DB_PORT:-5432}/pit?sslmode=disable"
export PIT_TEST_DATABASE_URL="$DATABASE_URL"
go build -o bin/ ./...
go test -race ./...
```

Each test uses its own temporary schema, so tests do not change the data of the engine. Without `PIT_TEST_DATABASE_URL`, the database tests are skipped.

To run the engine without Docker, stop the one in Docker and set:

```
export PIT_APP_ID=<number of the App>
export PIT_PRIVATE_KEY_FILE=<path of its private key, outside this folder>
export PIT_REPO=<owner/name>
export PIT_POLICY_FILE=<path of your policy file>
export PIT_AI_KEY_FILE=<path of the key for the AI, if it needs one>
./bin/engine
```

Webhooks are optional. Set `PIT_WEBHOOK_SECRET` to turn them on. Pit then listens at `/webhook` on `127.0.0.1:8080`, or on the address in `PIT_WEBHOOK_ADDR`.

Stop the engine with Ctrl+C. Set `PIT_LOG_LEVEL` to `debug`, `info`, `warn` or `error` to change how much it logs.
