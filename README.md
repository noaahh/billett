# billett

`billett` turns SBB receipt emails into a personal journey log: what your Swiss public transport cost, where it took you, and how long you were on the move. Self-hosted, one Go process, one SQLite file.

![The Journeys view: a month of trips with spend, distance and time in one sentence](docs/screenshots/journeys.png)

It reads EasyRide receipts and SBB online purchases from Gmail, a Takeout archive or `.eml` files dropped on the page, finds each trip's route and draws it on a map. Whatever needs a decision waits in one Review list.

| Review | Map | Phone |
| --- | --- | --- |
| ![Review: tickets to confirm, timing to check, failed routes](docs/screenshots/review.png) | ![Map: corridors weighted by trips](docs/screenshots/map.png) | ![The journey log at phone width](docs/screenshots/phone.png) |

Distance, time and the map count only trips that happened: EasyRide rides, and tickets once you confirm you travelled. Spend counts every ticket you bought, also those you mark as not travelled. A day pass such as a Tageskarte counts in spend but has no route, so it is never mapped. A bicycle ticket or reservation bought with your ticket counts in spend and adds no second trip.

## Quick start

With Docker Compose:

```sh
git clone https://github.com/noaahh/billett.git && cd billett
cp .env.example .env   # set BILLETT_AUTH_PASSWORD, e.g. from: openssl rand -base64 32
docker compose up -d   # then open http://127.0.0.1:8080
```

For HTTPS through Caddy, point a domain at the host, set `BILLETT_DOMAIN` in `.env` and run `docker compose --profile public up -d`.

On NixOS, the flake's module runs it as a hardened systemd service on `127.0.0.1:8080`:

```nix
inputs.billett.url = "github:noaahh/billett";
# in the host's modules
imports = [ inputs.billett.nixosModules.default ];
services.billett = {
  enable = true;
  environment.BILLETT_AUTH_USERNAME = "owner";
  authPasswordFile = "/run/secrets/billett-auth-password";
};
```

To look around first, `go run ./cmd/billett seed-demo -sample -db demo.sqlite` writes a fictional log, and `go run ./cmd/billett serve -db demo.sqlite` serves it.

Old receipts go in with `billett import *.eml` or, from a [Google Takeout](https://support.google.com/accounts/answer/3024190) mail export, `billett import-mbox "Takeout/Mail/All mail.mbox"`. Imports skip what is already there.

## Connect Gmail

`billett` polls Gmail with read-only access and imports new receipts on its own.

1. In the [Google Cloud console](https://console.cloud.google.com/), create a project and enable the Gmail API.
2. Set the OAuth consent screen to External, add yourself as a user, and publish it as In production. In Testing, Google expires the access after 7 days.
3. Create an OAuth client of type Web application with the redirect URI `https://<your billett address>/api/gmail/callback`.
4. Give the service `BILLETT_GMAIL_WEB_CLIENT_ID`, `BILLETT_GMAIL_WEB_CLIENT_SECRET` and `BILLETT_PUBLIC_URL` (on NixOS `gmail.webClientIdFile`, `gmail.webClientSecretFile` and `publicUrl`), restart it, and click Connect Gmail in the status bar.

The status bar turns red with Reconnect Gmail when access stops working. `billett fetch-gmail --since 2024-01-01` imports older mail. After an upgrade that parses receipts better, `POST /api/gmail/reparse?since=2024-01-01` (or `fetch-gmail` with `--reparse`) parses them again in place and keeps your confirmations and edits. Without a public address, a Desktop app client and `billett gmail-auth` print a refresh token for `BILLETT_GMAIL_CLIENT_ID`, `BILLETT_GMAIL_CLIENT_SECRET` and `BILLETT_GMAIL_REFRESH_TOKEN` instead.

## Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `BILLETT_ADDR` | `127.0.0.1:8080` | Listen address; a non-loopback one requires a password |
| `BILLETT_DB` | `./data/billett.sqlite` | Database path |
| `BILLETT_AUTH_USERNAME`, `BILLETT_AUTH_PASSWORD` | empty | Basic auth for the dashboard |
| `BILLETT_PUBLIC_URL` | empty | Public address, for the Gmail redirect |
| `BILLETT_GMAIL_INTERVAL` | `15m` | Time between Gmail checks |
| `BILLETT_DOMAIN` | `journeys.example.com` | Caddy hostname in the public Compose profile |

Every secret also reads from a file named by the same variable with a `_FILE` suffix.

## Good to know

Back up with `billett backup --output FILE` while it runs, and restore with `billett restore --from FILE --replace` while it is stopped. Migrations only move forward, so back up before upgrading. Once Gmail is connected, the database and its backups hold the Gmail token: keep them private.

Route lookups send stations, dates and times to `transport.opendata.ch`, and stop coordinates to OSRM and Overpass for the line geometry; the Map view loads its tiles from OpenStreetMap.

Development needs Go `1.26`: `go test ./...`, `go vet ./...` and `nix flake check`. Released under the [MIT License](LICENSE).
