# freebeamer-garage

The garage itself: its details, its settings (with a change log), and the
phones and adapters it has paired. Phase 2 of
[the services plan](https://github.com/freebeamer/core/blob/main/docs/vehicle-garage-accounts-services-plan.md).

> [!WARNING]
> Experimental software.

People sign in at [auth](https://github.com/freebeamer/auth); their garage
memberships and rights live in [accounts](https://github.com/freebeamer/accounts).
Every request here carries an accounts access token (obtained by exchanging
an auth session at accounts' `POST /v1/tokens`), which this service verifies
with the keys accounts publishes. All data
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
| `GET /.well-known/freebeamer` | none | Where this deployment's services are (see below) |
| `GET /healthz` | none | Checks the database |

Rights are read from the access token, so a role change applies here within
one token lifetime (15 minutes).

### Internal API

On `--internal-addr` (default `:8081`), never published outside the Docker
network, with `Authorization: Bearer $FREEBEAMER_INTERNAL_TOKEN`:

| Method and path | Purpose |
|---|---|
| `GET /internal/v1/garages/{garage}/settings` | For the vehicles service, which caches it for up to 30 seconds |

## Service discovery

`GET /.well-known/freebeamer` tells the desktop and phone apps where
everything is, so a technician only types the garage server's address:

```json
{"freebeamer": 1, "services": {"auth": "https://shop.example.com/auth",
  "accounts": "https://shop.example.com/accounts", "garage": "https://shop.example.com/garage",
  "vehicles": "https://shop.example.com/vehicles", "relay": "https://relay.shop.example.com"}}
```

Set the URLs with `FREEBEAMER_PUBLIC_AUTH_URL`, `…_ACCOUNTS_URL`,
`…_GARAGE_URL`, `…_VEHICLES_URL` and `…_RELAY_URL` (or the `--public-*-url`
flags). Unset ones are left out.

### Federation identity

For vehicle history transfers with other garages' servers, the document also
carries this server's identity:

```json
{"server_url": "https://shop.example.com/garage", "garage_name": "Bavaria Tuning",
 "federation_api": "https://shop.example.com/vehicles", "transfers": "accepting",
 "keys": [{"id": "66687aadf862bd77", "ed25519_public_key": "…"}]}
```

- **Key:** the vehicles service holds the private key and signs calls to
  other servers. Create it with `freebeamer-vehicles federation-key create`,
  then give the printed public key to this service as
  `FREEBEAMER_FEDERATION_PUBLIC_KEY`.
- **Garage:** `FREEBEAMER_FEDERATION_GARAGE_ID` names the one garage this
  deployment federates for. Its name and its `incoming_transfers_enabled`
  setting (`accepting` or `disabled`) are published.
- **Requirements:** both values need the public garage and vehicles URLs.
  `server_url` is the public garage URL, which is how other servers name
  this one.
- **Key rotation:** after `freebeamer-vehicles federation-key rotate`, set
  the new public key and add the printed endorsement to
  `FREEBEAMER_FEDERATION_KEY_ENDORSEMENTS`. This list is comma-separated;
  keep the earlier entries. The endorsements are published as
  `endorsements`, and other servers follow them from the key they pinned
  without a manager's help.
- **Freshness:** with federation on, the document is cached for at most 60
  seconds. The vehicles service enforces the setting itself in any case.

See the vehicles README for how transfers work.

## Creating a garage

Garages are created by the operator with the CLI. Create the owner at auth
first; it prints their tuner ID. The garage service then asks accounts
(internal API) to make that tuner the first owner. If that fails, no garage
is created.

```sh
docker exec freebeamer-auth /app/freebeamer-auth tuner create --username otto --db /data/freebeamer-auth.sqlite   # prints "tuner id: …"
docker exec freebeamer-garage /app/freebeamer-garage garage create --name "Bavaria Tuning" --owner-id <tuner id>
```

The owner can then sign in (auth login, then accounts `POST /v1/tokens`) and
manage members, settings and devices.

## Running

Start [accounts/deploy](../accounts/deploy) first: it creates the
`freebeamer` network and the Postgres with the `garage` database. Then:

```sh
cd deploy
cp .env.example .env      # same values as accounts/deploy/.env
docker compose up -d --build
```

The service listens on `127.0.0.1:8097`.

## Tests

```sh
FREEBEAMER_GARAGE_TEST_DATABASE_URL=postgres://… go test ./...
```

Without the variable the database tests skip. `TestWithAuthAndAccounts` runs
the real auth and accounts services next to garage: it creates a garage
through the accounts internal API, signs in at auth, exchanges the session at
accounts, and uses the access token here. CI runs everything against a
PostgreSQL service container.

## License

[MIT](LICENSE).
