# Tools service

The backend for the Tools app: Folio markdown notes with virtual folders and an exclusive edit lock, plus saved Stencil patterns.

[![Go Version](https://img.shields.io/badge/Go-%3E%3D1.27.3-00add8?style=flat-square&logo=go)](https://golang.org/)
[![gRPC](https://img.shields.io/badge/gRPC-API-244c5a?style=flat-square&logo=grpc)](https://grpc.io/)
[![PostgreSQL](https://img.shields.io/badge/Database-PostgreSQL-4169E1?style=flat-square&logo=postgresql)](https://www.postgresql.org/)

## Overview

The tools service stores each user's Folio notes and enforces their quotas. Folders are virtual: every note carries a `folder` path prefix, so empty folders disappear and moving a folder rewrites the prefix on all of its notes in one transaction. It also stores each user's saved Stencil patterns.

> [!NOTE]
> The service is multi-tenant: every row belongs to its owning user, and every query and procedure is scoped by `userId`.

## Architecture

- **Framework**: Standard library `net` with `google.golang.org/grpc` for the RPC server
- **Database driver**: Direct PostgreSQL interactions via `jackc/pgx/v5`
- **Validation**: Incoming RPC requests are intercepted by a middleware using `buf.build/go/protovalidate`; the procedures validate folders and titles again
- **Logging**: Structured logging via `log/slog`

### Project structure

- `controller/`: gRPC service implementations
- `db/`: Database connection setup and pooling, plus the SQL integration tests
- `internal/`: gRPC status errors (interceptors and server setup come from `grpcx` in the contracts module)
- `sql/`: Schema definitions, stored procedures, and role grants
- `main.go`: Application entrypoint and dependency wiring

## Folio

- **Listing** returns metadata only (no content) with the user's quota and usage. Content is loaded per note.
- **Folders and titles**: folders have at most 10 segments of 1 to 64 characters and 255 characters in total, with no `.` or `..` segments. Titles are unique within a folder, ignoring case, and folder matching for moves and deletes ignores case too.
- **Edit lock**: a 120 second lease on the note row, tied to a per-tab editor id. Calling `LockNote` again renews it, saving extends it, and `take_over` takes it from another editor. Saving needs the live lease and the current version; renaming and deleting are blocked only while another editor holds a live lease.
- **Quotas**: 500 notes and 50 MB per user by default (`tools.note_quota` overrides them). Creates and saves take a per-user advisory lock, so parallel requests cannot exceed the limits.

## Stencil

- **RPCs**: `ListPatterns` (ordered by title, ignoring case), `SavePattern` (`id` 0 creates, otherwise updates the user's pattern) and `DeletePattern`. Only patterns are stored; pasted data never reaches the service.
- **Fields**: title of 1 to 100 characters, unique per user ignoring case; pattern up to 20000 bytes; delimiter of 1 to 8 characters; `has_header` and `trim` flags. Pattern and delimiter are stored verbatim, so a tab or a single space is a valid delimiter.
- **Limit**: 200 patterns per user, enforced under a per-user advisory lock like the Folio note quota.

## Database security

- Operates strictly under the `tools` schema of the shared `infra` database
- Connects using the `tools_service` database role, which does **not** have direct `INSERT`, `UPDATE`, or `DELETE` permissions on tables
- All writes go through `security definer` functions that return an `outcode`
- No foreign keys; the procedures clean up linked rows

## Getting started

### Prerequisites

- Go 1.27.3 or higher
- PostgreSQL 18+ database instance built with `lz4` (the official images are)

### Database setup

The scripts in `sql/` assume a database named `infra`. Run them as the database owner in this order:

```bash
for f in master note pattern; do
  psql -d infra -v ON_ERROR_STOP=1 -1 -f sql/$f.sql
done
```

The scripts are re-runnable: tables and indexes use `if not exists`, and functions and grants are re-created. `master.sql` creates the `tools_service` role with a placeholder password, so set a real one with `alter role tools_service password '…';`.

### Configuration

| Variable | Description | Required |
| :--- | :--- | :---: |
| `POSTGRES_URL` | Connection string for the PostgreSQL database | **Yes** |
| `PORT` | The port on which the gRPC server will listen (Default: `7298`) | No |
| `INTERNAL_BIND_IP` | Private IP to listen on (the address the gateway dials). No default | **Yes** |
| `INTERNAL_AUTH_TOKEN` | Shared secret (32+ chars) the gateway must send as `authorization: Bearer <token>`. Same value on every service and the gateway | **Yes** |
| `INTERNAL_TLS_CERT` / `INTERNAL_TLS_KEY` | PEM certificate and key; enables TLS on the gRPC listener when both are set | No |
| `RPC_TIMEOUT_MS` | Upper bound per RPC (default `5000`). A shorter deadline sent by the gateway wins | No |

### Running locally

```bash
go run main.go
```

### Tests

```bash
go test ./...
TOOLS_TEST_POSTGRES_URL=postgres://postgres:postgres@localhost:5432/infra go test -tags integration ./...
```

The integration tests drop and recreate the `tools` schema in the database they are given, so never point them at a real one.

## Deployment

The service is containerized and leverages a manually triggered GitHub Actions workflow (`.github/workflows/main.yml`, `workflow_dispatch`) for builds and deployment to a remote VM using Podman. The deploy step pins the VM's SSH host key through the `VM_SSH_FINGERPRINT` repository secret, next to `VM_IP`, `VM_USER` and `VM_KEY`. `PAT_TOKEN` gives the image build access to the private contracts module.
