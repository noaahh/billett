# billett

`billett` turns SBB receipt emails into a personal journey log. It is an expense tracker for Swiss public transport and, at the same time, a way to reflect on your travels: every ticket becomes a line in a ledger, a route on a map, and part of your spend, distance, and time totals.

The process is meant to be automatic and straightforward. Receipts arrive by polling your Gmail read-only or a one-time import of your mail archive, parsing and route reconstruction happen in the background, and the dashboard answers at a glance what your travel cost and where it took you.

Everything runs self-hosted as one Go process with an embedded browser interface and a SQLite database. The repository includes a secured container deployment, automatic HTTPS through Caddy, read-only Gmail polling, historical MBOX import, data correction, verified backup and restore, and portable exports.

## What it does

- Parses German EasyRide receipts and route-based tickets from `Ihr Online-Kauf bei der SBB` emails.
- Imports individual `.eml` files, Gmail Takeout MBOX archives, browser uploads, and receipts it polls from Gmail on a schedule.
- Records every ingestion attempt with its parser version and outcome.
- Deduplicates messages and individual tickets without losing the ingestion history.
- Separates observed EasyRide journeys from purchased tickets whose actual use is unconfirmed.
- Reconstructs route geometry in a background queue and records provider provenance.
- Supports correcting, excluding, rerouting, and deleting journeys in the dashboard.
- Exports journey data as JSON, CSV, or GeoJSON.
- Creates online SQLite backups and verifies backups before restore.

## Data meaning

An EasyRide receipt is treated as evidence of an observed journey. A normal ticket purchase is stored as an unconfirmed ticket until the owner confirms it in the dashboard. Ticket validity dates do not count as actual travel times.

| Field | Values | Meaning |
| --- | --- | --- |
| `evidenceType` | `observed`, `ticket` | EasyRide records an observed ride. A normal purchase records a ticket. |
| `occurrenceStatus` | `confirmed`, `unconfirmed`, `excluded` | Controls whether journey analytics include the record. |
| `timeSource` | `recorded`, `validity_window`, `user_supplied`, `timetable_estimate` | States what the validity timestamps represent. |

Dashboard journey, distance, duration, mode, and map metrics include only confirmed journeys. Spend includes purchased tickets, including unconfirmed tickets.

Route reconstruction is analytical metadata, not proof that a journey occurred. `transport.opendata.ch` only answers for the timetable period it has loaded, which moves at every December timetable change, so a date before or after it has no timetable. For such a date, and for any journey older than three months whose lookup fails, `billett` reuses an existing local route for the same corridor or uses current timetable topology. These results are marked as estimated and retain a route data version. A ticket without a recorded departure is looked up at noon, or at the start of its validity when noon lies outside it, and a connection departing well outside the validity window is never chosen.

A failed route shows a short reason in the dashboard and as `routeFailure` in `GET /api/journeys`; the provider's raw answer stays in `routeSummary`.

## Start with Docker Compose

```sh
git clone https://github.com/noaahh/billett.git
cd billett
cp .env.example .env
openssl rand -base64 32
```

Put the generated password in `BILLETT_AUTH_PASSWORD` inside `.env`, then start the service:

```sh
docker compose up -d
docker compose ps
```

Open `http://127.0.0.1:8080` and sign in with the configured credentials. Compose pulls `ghcr.io/noaahh/billett:latest` when available and can build the image from the checkout when it is not.

To expose the service with automatic HTTPS, point the configured domain to the host, set `BILLETT_DOMAIN` in `.env`, and enable the public profile:

```sh
docker compose --profile public up -d
```

The public deployment requires `BILLETT_AUTH_USERNAME` and `BILLETT_AUTH_PASSWORD`. The application also refuses a non-loopback listen address when authentication is absent. Do not expose Basic authentication over plain HTTP.

## Operate

`GET /api/health` is intentionally unauthenticated so container and external health checks can use it. It reports the application version, SQLite schema version, database reachability, whether authentication is configured, and the state of Gmail polling. It answers `503` when Gmail is connected but no pass has succeeded for four intervals (at least an hour) since the service started or Gmail was last reconnected, which usually means the Gmail grant was revoked. A Web client that was never connected does not count as failing.

Back up while the service is online, copy the result off the host, and verify it:

```sh
docker compose exec -T billett \
  billett backup --output /data/backups/billett-$(date -u +%Y%m%dT%H%M%SZ).sqlite
docker compose cp billett:/data/backups/billett-20260808T120000Z.sqlite ./backups/
billett verify-database ./backups/billett-20260808T120000Z.sqlite
```

Restore with the service stopped. The current database is preserved as a verified `.before-restore-*` copy before being replaced:

```sh
docker compose stop billett
docker compose cp ./backups/billett-20260808T120000Z.sqlite billett:/data/restore.sqlite
docker compose run --rm billett restore --from /data/restore.sqlite --replace
docker compose up -d billett
```

To rebuild every route that failed or was never built, use "Rebuild failed routes" above the journey table, `POST /api/routes/requeue`, or `billett requeue-routes`. Each only queues the journeys for the background route worker and leaves journeys already waiting alone, so repeating it is harmless. `?scope=all` and `-all` queue every journey instead, for example after a matcher fix. A running server picks up routes the command queued within a minute.

Schema migrations apply automatically on startup and only move forward, so create a verified backup before upgrading. Once Gmail is connected from the dashboard, the database and its backups hold the Gmail refresh token, so keep backups as private as the secrets themselves. Raw source emails are not retained unless `BILLETT_RAW_ARCHIVE_DIR` is set; when enabled, that directory contains personal data and belongs under the same backup, access, and deletion policy as the database.

## Run on NixOS

The repository is a Nix flake. It provides the `billett` package for x86_64-linux, aarch64-linux and aarch64-darwin, and a NixOS module that runs `billett serve` as a hardened systemd service with a dynamic user. Add it as an input of the system flake and import the module:

```nix
inputs.billett = {
  url = "github:noaahh/billett";
  inputs.nixpkgs.follows = "nixpkgs";
};

# in the host's modules
imports = [ inputs.billett.nixosModules.default ];

services.billett = {
  enable = true;
  environment.BILLETT_AUTH_USERNAME = "owner";
  authPasswordFile = "/run/secrets/billett-auth-password";
  publicUrl = "https://billett.example.com";
  gmail = {
    webClientIdFile = "/run/secrets/billett-gmail-web-client-id";
    webClientSecretFile = "/run/secrets/billett-gmail-web-client-secret";
  };
};
```

`gmail.webClientIdFile` and `gmail.webClientSecretFile` hold the Web application client for connecting Gmail from the dashboard and need `publicUrl`. For a token from `billett gmail-auth` instead, or as a fallback, set `gmail.clientIdFile`, `gmail.clientSecretFile` and `gmail.refreshTokenFile` together.

The service listens on `127.0.0.1:8080` by default (`address`, `port`) and keeps its database at `/var/lib/billett/billett.sqlite`. Secret files reach it as systemd credentials, so they can stay readable by root only, as sops-nix and agenix leave them. `environment` holds non-secret settings and ends up in the Nix store; `environmentFile` takes `KEY=value` secrets without a file option, such as `GEOPS_API_KEY`. The service can write only below `/var/lib/billett`, so a raw archive directory has to live there too.

`installCli = true` puts `billett` on the system path. Pass it `-db /var/lib/billett/billett.sqlite`. `billett backup` is safe while the service runs; stop the service before commands that write, such as `restore` or `import`, or files they create in the state directory end up owned by root.

## Run from source

Go `1.26` is required.

```sh
BILLETT_AUTH_USERNAME=owner \
BILLETT_AUTH_PASSWORD='replace-this' \
go run ./cmd/billett serve
```

The default address is `127.0.0.1:8080` and the default database is `./data/billett.sqlite`.

## Import existing history

Individual saved messages can be imported together:

```sh
billett import receipt-1.eml receipt-2.eml
```

For Gmail history, request a Mail export from [Google Takeout](https://support.google.com/accounts/answer/3024190), extract the archive, then import its MBOX file:

```sh
billett import-mbox --report import-report.json Takeout/Mail/All\ mail.mbox
```

The importer continues past unsupported messages, reports duplicates separately, and writes an optional machine-readable report. Run the same import again safely if a batch is interrupted.

## Automatic Gmail polling

`billett serve` can poll a Gmail mailbox through the Gmail API with the read-only scope (`gmail.readonly`): it can read messages but never send, label, archive or delete them. Every pass searches for both receipt kinds from SBB senders over the lookback window, skips messages it already handled, and imports the rest. New journeys go straight to route matching.

Gmail access is an OAuth refresh token, which comes from one of two consent flows. The dashboard flow is the one to use when billett runs on a server: the owner clicks "Connect Gmail" or "Reconnect Gmail" in the dashboard footer, goes through Google's consent screen and lands back on the dashboard with polling running again, with no command, secret file or restart. The command-line flow, `billett gmail-auth`, prints a token to put in the environment and still works as before.

The Google Cloud side is done once:

1. In the [Google Cloud console](https://console.cloud.google.com/), create a project and enable the Gmail API.
2. Configure the OAuth consent screen as External, add yourself as a user, and set the publishing status to In production. In Testing, Google expires refresh tokens after 7 days. As the only user of an unverified app you click through Google's "unverified app" warning once; verification is only needed for apps with more users.
3. Create the OAuth client for the flow you use, as below.

### Connect from the dashboard

Create an OAuth client of type Web application. Under Authorized redirect URIs add the dashboard's public address followed by `/api/gmail/callback`, exactly, for example:

```text
https://billett.example.com/api/gmail/callback
```

It needs no authorized JavaScript origin. Then give the service the client and its address:

```sh
BILLETT_GMAIL_WEB_CLIENT_ID=...
BILLETT_GMAIL_WEB_CLIENT_SECRET=...
BILLETT_PUBLIC_URL=https://billett.example.com
```

The client ID and secret also read from files named by `BILLETT_GMAIL_WEB_CLIENT_ID_FILE` and `BILLETT_GMAIL_WEB_CLIENT_SECRET_FILE`. On start the service logs the redirect URI it uses, which has to match the one registered. A Desktop app client cannot do this: Google only lets it redirect to a loopback address.

The consent start and the callback sit behind the dashboard's Basic authentication; the browser resends the cached credentials when Google sends it back. A single-use `state`, bound to a short-lived cookie in the browser that started the consent, and PKCE protect the exchange, and the consent asks for offline access with a fresh prompt, so Google returns a new refresh token every time. billett stores that token in its database, where it takes precedence over `BILLETT_GMAIL_REFRESH_TOKEN`, and the next pass runs right away. Reconnecting with another Google account switches the mailbox. The token is never logged or returned by the API, but it is in the database and so in every backup.

### Connect from the command line

Create an OAuth client of type Desktop app and run the consent flow on a machine with a browser. It prints the refresh token:

```sh
BILLETT_GMAIL_CLIENT_ID=... BILLETT_GMAIL_CLIENT_SECRET=... billett gmail-auth
```

Set `BILLETT_GMAIL_CLIENT_ID`, `BILLETT_GMAIL_CLIENT_SECRET` and `BILLETT_GMAIL_REFRESH_TOKEN` for the service. Each also reads from a file named by the same variable with a `_FILE` suffix. The three go together. A token from the dashboard overrides this one; this one stays the fallback, and is used again if the Web client that issued the stored token is no longer configured.

### Connection state

The dashboard footer shows whether Gmail is connected, never connected or failing, and when a pass last succeeded. `/api/health` reports the same under `mailPolling.state` (`off`, `never_connected`, `connected` or `failing`), along with `grantSource` (`dashboard` or `environment`).

The grant lasts until you revoke billett under Third-party access in your Google account or change the account password, which revokes refresh tokens with Gmail scopes. Then reconnect from the dashboard, or run `billett gmail-auth` again and replace the refresh token.

To import history, run one pass from a start date. It uses the same credentials and skips what is already imported; a running server queues the new journeys for route matching on its next pass:

```sh
billett fetch-gmail --since 2024-01-01
```

The default search is `from:sbb.ch {subject:"EasyRide Kaufquittung" subject:"Ihr Online-Kauf bei der SBB"}`; `BILLETT_GMAIL_QUERY` replaces it. Spam and trash are never searched.

## Commands

```text
billett serve
billett import receipt.eml [...]
billett import-mbox --report report.json mail.mbox
billett gmail-auth
billett fetch-gmail --since 2024-01-01
billett backup --output backup.sqlite
billett restore --from backup.sqlite --replace
billett requeue-routes [-all]
billett export --format json|csv|geojson --output FILE
billett verify-database file.sqlite
billett smoke-route
billett seed-demo
billett version
```

Every database command accepts `-db`. The `BILLETT_DB` environment variable provides the same setting.

## Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `BILLETT_ADDR` | `127.0.0.1:8080` | HTTP listen address |
| `BILLETT_DB` | `./data/billett.sqlite` | SQLite database path |
| `BILLETT_AUTH_USERNAME` | empty | Dashboard and management API user |
| `BILLETT_AUTH_PASSWORD` | empty | Dashboard and management API password (or `BILLETT_AUTH_PASSWORD_FILE`) |
| `BILLETT_RAW_ARCHIVE_DIR` | empty | Optional private raw email archive |
| `BILLETT_PUBLIC_URL` | empty | Address the dashboard is reached at; the Gmail redirect URI is this plus `/api/gmail/callback` |
| `BILLETT_GMAIL_WEB_CLIENT_ID` | empty | OAuth Web application client ID for connecting Gmail from the dashboard |
| `BILLETT_GMAIL_WEB_CLIENT_SECRET` | empty | Its client secret |
| `BILLETT_GMAIL_CLIENT_ID` | empty | OAuth Desktop app client ID for `billett gmail-auth` |
| `BILLETT_GMAIL_CLIENT_SECRET` | empty | Its client secret |
| `BILLETT_GMAIL_REFRESH_TOKEN` | empty | Refresh token from `billett gmail-auth`; a dashboard connection overrides it |
| `BILLETT_GMAIL_INTERVAL` | `15m` | Time between polling passes |
| `BILLETT_GMAIL_LOOKBACK` | `720h` | How far back each pass searches |
| `BILLETT_GMAIL_QUERY` | SBB receipts | Gmail search for receipt messages |
| `GEOPS_API_KEY` | empty | Optional personal geOps routing key |
| `OSRM_URL` | public OSRM demo endpoint | Road geometry service |
| `OVERPASS_URL` | `https://overpass.osm.ch/api/interpreter` | Rail geometry service |
| `BILLETT_DOMAIN` | `journeys.example.com` | Caddy hostname in the public Compose profile |
| `BILLETT_VERSION` | `latest` | Container image tag |

## External service boundary

The application, database, parser, and dashboard are self-hosted. Depending on configuration, Gmail polling and route reconstruction use the Gmail API, `transport.opendata.ch`, OSRM, Overpass, geOps, OpenStreetMap tiles, and the Leaflet assets served by `unpkg.com`.

The default OSRM endpoint is a public demonstration service. Point `OSRM_URL` and `OVERPASS_URL` at services you operate when you need a controlled availability or privacy boundary. Route matching sends the origin, destination, date, validity time, and scheduled stop coordinates to the configured providers.

## Development

```sh
go test ./...
go vet ./...
docker build --tag billett:dev .
nix flake check
nix fmt
```

Released under the [MIT License](LICENSE).
