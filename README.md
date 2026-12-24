# Pit

Pit will check pull requests against approved requirements, warn early when two of them clash, and merge them safely through a queue. It is a GitHub App that you run on your own computer.

**Status: early development.** Nothing here is ready to use yet. The plan is in [`SPEC.md`](SPEC.md).

## Build and test

You need Go 1.27 or newer.

```
go build -o bin/ ./...
go test -race ./...
./bin/engine
```

Stop the engine with Ctrl+C. Set `PIT_LOG_LEVEL` to `debug`, `info`, `warn` or `error` to change how much it logs.

`compose.yml` starts Postgres for development. The engine does not use it yet.

```
echo "PIT_DB_PASSWORD=<any password>" > .env
docker compose up -d --wait
```

## License

[MIT](LICENSE)
