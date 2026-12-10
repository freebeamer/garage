# freebeamer-garage

The garage itself: its details, its settings (with a change log), and the
phones and adapters it has paired. Phase 2 of
[the services plan](../core/docs/vehicle-garage-accounts-services-plan.md).

People and rights are not here; they live in
[accounts](../accounts/README.md). Every request carries an accounts access
token, which this service verifies with the keys accounts publishes. All data
is scoped to the garage named in that token: public URLs contain no garage
ID, so a member of one garage can't address another garage's data.

## API

| Method and path | Right | Purpose |
|---|---|---|
| `GET /v1/garage` | any member | Name, address, phone |
| `PUT /v1/garage` | `garage.manage` | `{name, address, phone}` |
| `GET /v1/garage/settings` | any member | `{incoming_transfers_enabled, updated_by, updated_at}` |
| `PUT /v1/garage/settings` | `garage.manage` | `{incoming_transfers_enabled: false}` turns off incoming vehicle-history transfer requests. Every real change is logged. |
| `GET /v1/garage/settings/audit?limit=N` | `garage.manage` | Setting changes, newest first, with who made them |
| `GET /v1/garage/devices?include_retired=true` | any member | Paired phones and adapters |
| `POST /v1/garage/devices` | `devices.pair` | `{relay_client_id, label, kind: phone\|adapter}`. A relay client can belong to one garage at a time (`409 device_in_use`). |
| `PATCH /v1/garage/devices/{id}` | `devices.pair` | `{label}` |
| `DELETE /v1/garage/devices/{id}` | `devices.pair` | Retire. The record is kept as history; the relay client can be paired again. |
| `GET /healthz` | none | Checks the database |

Rights are read from the access token, so a role change applies here within
one token lifetime (15 minutes).

### Internal API

On `--internal-addr` (default `:8081`), never published outside the Docker
network, with `Authorization: Bearer $FREEBEAMER_INTERNAL_TOKEN`:

| Method and path | Purpose |
|---|---|
| `GET /internal/v1/garages/{garage}/settings` | For the vehicles service, which caches it for up to 30 seconds |

## Creating a garage

Garages are created by the operator with the CLI. The owner must already
have an account; the garage service asks accounts (internal API) to make
them its first owner. If that fails, no garage is created.

```sh
docker exec -i freebeamer-accounts /app/freebeamer-accounts account create --email owner@example.com --name "Owner" <<< 'a-long-password'
docker exec freebeamer-garage /app/freebeamer-garage garage create --name "Bavaria Tuning" --owner-email owner@example.com
```

The owner can then log in at accounts and manage members, settings and
devices.

## Running

Start [accounts/deploy](../accounts/deploy) first: it creates the
`freebeamer` network and the Postgres with the `garage` database. Then:

```sh
cd deploy
cp .env.example .env      # same values as accounts/deploy/.env
docker compose up -d --build
```

The service listens on `127.0.0.1:8097`. The image is built from the
workspace root, because it needs the `accounts` module, which isn't
published yet (see the `replace` in `go.mod`).

## Tests

```sh
FREEBEAMER_GARAGE_TEST_DATABASE_URL=postgres://… go test ./...
```

Without the variable the database tests skip. `TestWithAccountsService` runs
the real accounts service next to garage: it creates a garage through the
internal API, logs in, and uses the token here.
