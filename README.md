# Tools service

A multi-tenant backend for the platform's personal tools: Folio notes and Stencil patterns.

[![Go Version](https://img.shields.io/badge/Go-%3E%3D1.27.5-00add8?style=flat-square&logo=go)](https://go.dev/)
[![gRPC](https://img.shields.io/badge/gRPC-API-244c5a?style=flat-square&logo=grpc)](https://grpc.io/)
[![PostgreSQL](https://img.shields.io/badge/Database-PostgreSQL-4169E1?style=flat-square&logo=postgresql)](https://www.postgresql.org/)

## Overview

The tools service stores each user's Folio markdown notes and saved Stencil patterns. Folio folders are virtual: every note carries a `folder` path prefix, so empty folders disappear and moving a folder rewrites the prefix on all of its notes in one transaction. Stencil only stores patterns; the data a user renders through them never leaves the browser.

> [!NOTE]
> The service is multi-tenant: every row belongs to its owning user, and every query and procedure is scoped by `userId`. The gateway decides which users may use each tool (`tools.folio`, `tools.stencil`) and who may publish notes (`tools.folio-publish`).

## Architecture

This section explains the technologies and physical layout of the tools service.

- **Framework**: Standard library `net` with `google.golang.org/grpc` for the RPC server
- **Database driver**: Direct PostgreSQL interactions via `jackc/pgx/v5`
- **Validation**: Incoming RPC requests are intercepted by a middleware using `buf.build/go/protovalidate`; the procedures validate folders and titles again
- **Logging**: Idiomatic structured logging via `log/slog`

### Project structure

- `controller/`: gRPC service implementations (`folio/`, `stencil/`, `userdata/`)
- `db/`: Database connection setup and pooling, plus the SQL integration tests
- `internal/`: gRPC status errors (`faults/`) and the R2 storage and revalidation client for published notes (`publish/`); interceptors and server setup come from `grpcx` in the `infra-common` repository
- `sql/`: Schema definitions, stored procedures, and role grants
- `main.go`: Application entrypoint and dependency wiring
- `go.mod`: Dependency management

## Features

This section outlines the capabilities of the tools service.

- **Folio listing**: Returns metadata only (no content) with the user's quota and usage; content is loaded per note.
- **Folders and titles**: Folders have at most 10 segments of 1 to 64 characters and 255 characters in total, with no `.` or `..` segments. Titles are unique within a folder, ignoring case, and folder matching for moves and deletes ignores case too.
- **Edit lock**: A 120 second lease on the note row, tied to a per-tab UUIDv7 editor id. Calling `LockNote` again renews it, saving extends it, and `take_over` takes it from another editor. Saving needs the live lease and the current version; renaming and deleting are blocked only while another editor holds a live lease.
- **Quotas**: 500 notes and 50 MB per user by default (`tools.note_quota` overrides them, set by an admin). Creates and saves take a per-user advisory lock, so parallel requests cannot exceed the limits.
- **Search**: `SearchNotes` returns up to 10 notes by title and content, with a snippet that marks matches between `\x02` and `\x03`. It uses a GIN full-text index on the first 250,000 characters of each unencrypted note; longer notes also get a direct scan of the rest, and so do queries that find nothing. Encrypted notes match by title only, and not at all when `typing` is set.
- **History**: When `SaveNote` has `history` set (the gateway sets it for MCP edits), `tools.note_version` keeps the text from before the save. Edits by the same source within 10 minutes share one copy. Copies last 30 days, at most 20 per note and 50 MB per user, outside the note quota. `RestoreNoteVersion` keeps the replaced text first. Encrypting or deleting a note deletes its copies.
- **Encrypted notes**: Opt-in per note and encrypted in the browser, so the service only ever stores ciphertext; titles and folders stay plaintext. `tools.note_vault` holds one row per user with the password and recovery-key wraps of the vault key (salts, PBKDF2 iterations and wrapped keys, never a password or key). `GetNoteVault` returns it (absent until set up), `SetupNoteVault` creates it once (`ALREADY_EXISTS` after that), `UpdateNoteVault` replaces the password wrap, and the recovery wrap when all three recovery fields are sent, only at the current `version` (`ABORTED` on a mismatch, `NOT_FOUND` without a vault). `ResetNoteVault` deletes the vault and every encrypted note of the user, and refuses with `FAILED_PRECONDITION` while any encrypted note has a live edit lock. Saving or creating with `encrypted` needs a vault (`FAILED_PRECONDITION`) and content starting with `fv1.` (`INVALID_ARGUMENT`).
- **Stencil patterns**: `ListPatterns` (ordered by title, ignoring case), `SavePattern` (`id` 0 creates, otherwise updates) and `DeletePattern`. Titles are 1 to 100 characters and unique per user ignoring case; patterns are up to 20000 bytes; delimiters are 1 to 8 characters and stored verbatim, so a tab or a single space is valid. At most 200 patterns per user.
- **Publishing**: Users with `tools.folio-publish` can publish a plain (not encrypted) note as a public, read-only page at `FOLIO_PUBLIC_URL/<id>`. `PublishNote` snapshots the note's saved content into the private R2 bucket as `notes/<id>.json` (`{"v":1,"title":…,"updated_at":<RFC3339 UTC>,"markdown":…}`, `application/json; charset=utf-8`), then asks the Folio site to revalidate (`POST FOLIO_REVALIDATE_URL` with `Authorization: Bearer FOLIO_REVALIDATE_SECRET` and `{"id"}`; a failure only logs a warning). Publishing again uploads a fresh copy. `<id>` is a random UUIDv4 that the note keeps for good: `UnpublishNote` deletes the object but keeps the id, so publishing again reuses the link. `tools.published_note` holds one row per note (`publishedAt` null means unpublished). Deleting a note or folder deletes its objects, encrypting a published note is refused (`FAILED_PRECONDITION`), and publishing an encrypted note is refused too. At most 50 published notes per user by default (`maxPublished` in `tools.note_quota`, `RESOURCE_EXHAUSTED` beyond it). Storage errors return `UNAVAILABLE`, and the note is only marked published after the upload succeeds. `ListPublished` and the admin's `AdminListPublished`/`AdminUnpublishNote` list and unpublish notes, and `AdminListAllPublished` lists every user's published notes (newest first, each with its `user_id`) so the admin can see them in one place; `outdated` means the note changed after it was published. Without the R2 variables or a valid `FOLIO_PUBLIC_URL` publishing is off: the publish RPCs return `UNAVAILABLE` and the lists report `publishing_enabled: false` (they still list any rows left from when it was on).
- **User purge**: `UserDataService.PurgeUser` deletes the user's published objects from R2 first, then all of their notes, published-note rows, quota, encryption vault and patterns; if storage fails nothing is deleted, so a retry is safe. `ListUserIds` feeds the Console orphan report. Both are called only by the gateway.
- **Graceful shutdown**: Safely drains active connections and closes database pools on OS signals.

## Database security

- Operates strictly under the `tools` schema of the shared `infra` database
- Connects using the `tools_service` database role, which does **not** have direct `INSERT`, `UPDATE`, or `DELETE` permissions on tables
- All writes go through `security definer` database functions that return an `outcode`
- No foreign keys; the functions check and clean up linked rows

## Getting started

This section explains how to run the tools service locally.

### Prerequisites

- Go 1.27.5 or higher
- PostgreSQL 18+ database instance built with `lz4` (the official images are)
- Protocol buffer compilation tools if modifying definitions

### Database setup

The scripts in `sql/` assume a PostgreSQL 18 database named `infra`. Create the database, then run the scripts as the database owner in this order:

```bash
createdb infra
for f in master note pattern; do
  psql -d infra -v ON_ERROR_STOP=1 -1 -f sql/$f.sql
done
```

They set up a new server. Re-running them is safe (tables and indexes use `if not exists`, and functions and grants are re-created), but it doesn't change existing tables: an existing database is changed only through one-off scripts.

The `tools_service` role is created with a placeholder password, so set a real one with `alter role tools_service password '…';`.

### Configuration

Export these variables directly in your shell environment (see `.env.sample`; production passes the same keys with `--env-file`):

| Variable | Description | Required |
| :--- | :--- | :---: |
| `POSTGRES_URL` | Connection string for the PostgreSQL database | **Yes** |
| `PORT` | The port on which the gRPC server will listen (Default: `7298`) | No |
| `INTERNAL_BIND_IP` | Private IP to listen on (the address the gateway dials). No default | **Yes** |
| `INTERNAL_AUTH_TOKEN` | Shared secret (32+ chars) the gateway must send as `authorization: Bearer <token>`. Same value on every service and the gateway | **Yes** |
| `INTERNAL_TLS_CERT` / `INTERNAL_TLS_KEY` | PEM certificate and key; enables TLS on the gRPC listener when both are set | No |
| `RPC_TIMEOUT_MS` | Upper bound per RPC (default `5000`). A shorter deadline sent by the gateway wins | No |
| `R2_ACCOUNT_ID` | Cloudflare account id of the R2 bucket for published notes. Publishing is off unless all four `R2_*` credentials and the bucket are set, along with `FOLIO_PUBLIC_URL` | No |
| `R2_ACCESS_KEY_ID` / `R2_SECRET_ACCESS_KEY` | R2 API token with Object Read & Write on the bucket only | No |
| `R2_BUCKET` | Name of the private R2 bucket | No |
| `R2_ENDPOINT` | S3 endpoint override (default `https://<R2_ACCOUNT_ID>.r2.cloudflarestorage.com`), for tests | No |
| `FOLIO_PUBLIC_URL` | Absolute http(s) base of the public links, the Folio site's origin. Required when the `R2_*` variables are set: if it is missing or invalid, publishing stays off and a warning is logged at startup | With R2 |
| `FOLIO_REVALIDATE_URL` | The Folio site's revalidate endpoint, for example `https://folio.adityapunmiya.com/api/revalidate`. Without it (or the secret) the service skips revalidation and logs a warning at startup | No |
| `FOLIO_REVALIDATE_SECRET` | Shared secret (32+ chars) sent as `Authorization: Bearer <secret>`; same value as the Folio site's | No |
| `METRICS_ADDR` | `host:port` of the plain-HTTP Prometheus `/metrics` listener (gRPC counts and latency by service, method and code, plus Go runtime and process metrics), scraped by the local Alloy. Default `127.0.0.1:9298`; keep it on loopback, it has no authentication | No |

### Running locally

Run the service using the Go CLI:

```bash
go run main.go
```

To watch for file changes and automatically rebuild and restart the server, use [air](https://github.com/air-verse/air):

```bash
go install github.com/air-verse/air@latest
air
```

## Testing

`go test ./...` runs the unit tests. The stored procedures have integration tests in `db/` behind the `integration` build tag. They need a disposable PostgreSQL 18 database named `infra` and a superuser connection string, and they drop and re-create the `tools` schema:

```bash
TOOLS_TEST_POSTGRES_URL="postgres://postgres:<password>@127.0.0.1:5432/infra?sslmode=disable" go test -tags integration ./...
```

Never point them at a real database. Without the variable they are skipped. They include the publishing handlers, run against a fake storage and a local revalidate server, so they need no R2 bucket.

## Deployment

The deploy workflow first runs the tests (`.github/workflows/test.yml`) against a fresh PostgreSQL 18 and stops if they fail. They don't run on pushes.

The service is containerized and deployed by a manually triggered GitHub Actions workflow (`.github/workflows/main.yml`, `workflow_dispatch`), which builds the image and runs it with Podman on the applications box. The deploy step asks [SIDS](https://github.com/Aditya-0011/SIDS) on the server to start the new image, using a token GitHub creates for that run, so there are no deploy secrets. SIDS checks that `/version` reports the new commit and puts the old container back if it doesn't. To go back to an older version, run the workflow with its full commit in the version field. The container runs with `--restart always`, so the rootless `podman-restart` user service brings it back after a reboot. That needs a one-time setup on the box: `sudo loginctl enable-linger <user>` and `systemctl --user enable --now podman-restart.service`.
