# Board

Publish a measurement from CI and embed a line chart in an existing page. One
Go binary serves the admin portal, HTTP API, preview page and standalone
`widget.js`. PostgreSQL stores the datasets and their history.

```html
<div data-board="shop.latency"></div>
<script src="https://board.example.org/widget.js" defer></script>
```

All charts, measurements and point metadata are public. Keep credentials and
private build logs out of the data. The [Board proposal](https://github.com/goplus/board/issues/2)
covers the data model and LLGo Benchmarks integration.

## Run locally

The module supports Go 1.25 or newer. The `toolchain` directive in `go.mod`
selects Go 1.27.5 for CI and releases. Use a dedicated PostgreSQL database.
The role needs permission to create tables and indexes. Use a fresh database for this
version. The earlier benchmark prototype lacks owner IDs and first-write
timestamps. Startup creates missing tables and indexes but does not migrate
existing data.

1. [Register a GitHub OAuth app](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/creating-an-oauth-app)
   with homepage `http://127.0.0.1:8080` and callback
   `http://127.0.0.1:8080/auth/github/callback`.
2. Provide `BOARD_GITHUB_CLIENT_ID` and `BOARD_GITHUB_CLIENT_SECRET` through the
   environment. Allow the app to read membership of the configured GitHub team.
3. Set the database connection and a persistent token verification key.
   Generate the key once, keep it separate from PostgreSQL, and reuse it
   across restarts.

```sh
export BOARD_DATABASE_URL='postgres://localhost/board?sslmode=disable'
export BOARD_TOKEN_KEY="$(openssl rand -hex 32)"  # first setup only
go build -o board .
./board
```

| Variable | Default | Purpose |
| --- | --- | --- |
| `BOARD_ENV` | `auto` | Set to `production` to require a public HTTPS origin even on a loopback listener |
| `BOARD_ADDR` | `127.0.0.1:8080` | HTTP listener |
| `BOARD_BASE_URL` | `http://` plus the loopback listener in local development | Public origin for OAuth callbacks and embed snippets |
| `BOARD_GITHUB_ORG` | `goplus` | GitHub organization login |
| `BOARD_GITHUB_TEAM` | `board` | Team slug within the organization |
| `BOARD_GITHUB_CLIENT_ID`, `BOARD_GITHUB_CLIENT_SECRET` | Required | OAuth app credentials |
| `BOARD_DATABASE_URL` | Required | PostgreSQL DSN. Board defaults `connect_timeout` to five seconds if omitted or zero. |
| `BOARD_TOKEN_KEY` | Required | 32 random bytes, hex encoded, for verifying Board tokens |

## Production deployment

For a TLS proxy on the same host, start with the following settings. Replace
the example domain and supply the four required variables from the table
above through your deployment environment.

```sh
export BOARD_ENV=production
export BOARD_ADDR=127.0.0.1:8080
export BOARD_BASE_URL=https://board.example.org
```

In `auto` mode, binding to a non-loopback address (including `:8080` or
`0.0.0.0:8080`) also requires an explicit non-loopback HTTPS origin.
Set `production` behind a local proxy because Board cannot infer that a
loopback listener is exposed externally. Use a dedicated origin without a
path, query or fragment. Register `https://board.example.org/auth/github/callback`
with the OAuth app and verify its access to the configured team. Terminate
TLS at the proxy, preserve the original Host and restrict direct access to
the HTTP listener.

Monitor the service with `GET` or `HEAD` on these endpoints. Both are
anonymous and disable caching.

| Endpoint | Meaning |
| --- | --- |
| `/healthz` | Liveness. Returns `200` while the HTTP handler is responsive, including during a database outage. |
| `/readyz` | Readiness. A PostgreSQL ping has a two-second deadline. Returns `200` on success and `503` on failure or timeout. |

Use readiness to route traffic and liveness for process restarts. Neither
probe checks GitHub access. Verify a real team login before going live.
Keep credentials and OAuth callback query strings out of access logs.
Set request and rate limits at the
proxy. Both `limit=0` and large positive limits can return a whole dataset
in memory. Check consumers before limiting full reads. The Benchmarks preview
loads its run catalogs with `limit=0` even for a short chart history.

## Linux releases

Branch and pull request CI runs the Go, PostgreSQL and frontend tests, then
builds two standalone Linux binaries and a SHA-256 manifest. It starts the
AMD64 binary and checks both probes against PostgreSQL. The Actions
artifact `board-linux-<commit>` is retained for seven days. To build the same
files locally with the release toolchain, run `./scripts/build-release.sh`
from the repository root with Bash and `sha256sum` installed. Output goes to
`dist/`.

To publish a release, push a stable version tag such as `v0.1.0` on the
intended commit, or create that tag when publishing a release on GitHub.
The [release workflow](.github/workflows/release.yml) tests the tagged commit,
verifies the downloaded files and confirms the remote tag still points to
that commit. Only the publish job has write access. Branch pushes, pull
requests and prerelease tags do not publish releases.

For a new tag without a release, the workflow creates one with generated
notes. For an existing published release, it preserves the title and notes
and uploads only missing files. A retry skips files whose SHA-256 matches.
If an existing file is incomplete or has a different digest, the job stops
before uploading anything. It never replaces files or publishes a draft.
If the repository enforces immutable releases, push the tag alone so the
workflow can attach the files before publishing.

Download `board-linux-amd64`, `board-linux-arm64` and `SHA256SUMS` from the
same release into one directory. Verify them before running the binary
for the server's architecture.

```sh
sha256sum -c SHA256SUMS
# On x86-64 use board-linux-amd64. On AArch64 use board-linux-arm64.
chmod +x board-linux-amd64
./board-linux-amd64
```

## Create a dataset and authorize CI

Open [Manage](http://127.0.0.1:8080/admin). Sign in with GitHub and create
`shop.latency` with unit `ms` and series `East, West`. The ID is globally
unique and must match `[a-z0-9][a-z0-9._-]{0,127}`. Supply 1–64 unique names.
Their order defines the tuple layout. To change it, create a new dataset.

Only active members of the configured team can enter the portal. Board uses
[GitHub OAuth](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/authorizing-oauth-apps)
with PKCE and `read:org` to recheck [team membership](https://docs.github.com/en/rest/teams/members#get-team-membership-for-a-user)
on admin requests. Ownership is tied to the creator's numeric GitHub ID.
Sessions last one hour and reside in memory on a single server. Restarting it
requires signing in again. Pending sign-ins expire after 10 minutes. When
4,096 are pending, a new attempt replaces the oldest one. Anyone returning
from GitHub with an expired or replaced attempt must start again.

Enter a token label, click **Issue token** and save the value in your CI secret store as
`BOARD_TOKEN`. The portal displays the secret once. Only a keyed HMAC-SHA-256
digest and the token's ID, label, scope and lifecycle metadata are stored.
Each token applies to one dataset. The API has no dataset creation or token
management endpoint.

| Permission | Effect |
| --- | --- |
| Insert | Write a new X, including a late measurement. Enabled by default. |
| Rewrite | Never (default), within 168 hours of first insertion, or all history. |
| Delete | Remove a single point by X. Disabled by default. |

Use a separate delete-only token for cleanup. The portal only allows Insert
and Delete together with **All history** rewrite access. To change permissions,
issue a replacement token. All corrections and deletions use the data API.

The default lifetime on the form is 90 days. A blank lifetime has no expiry.
To rotate, issue another token, update the caller, verify a write and revoke
the previous token. Revoke exposed tokens immediately. Changing
`BOARD_TOKEN_KEY` invalidates every token in this installation.

### Owner handover

Team removal blocks future portal access. Existing Board tokens remain valid
until expiry or revocation. There is no automatic transfer or offboarding hook.

1. Before departure, pause writers and have the owner revoke the dataset's
   active tokens. Record the dataset ID and both numeric GitHub user IDs.
2. Verify the replacement is an active team member. Have the database operator
   lock the dataset row in a transaction, check the old owner, revoke any
   remaining active tokens for that dataset and update `board_datasets.owner_id`.
   Verify exactly one dataset changed before committing. For an emergency
   revocation without a successor, set `board_tokens.revoked_at` to the
   current time for unrevoked tokens of that dataset and leave ownership unchanged.
3. Have the new owner sign in, issue fresh credentials and verify an identical
   retry. Check the previous token returns `401` before resuming CI.

## Publish and query points

```sh
base=http://127.0.0.1:8080
curl -fsS -w '%{http_code}\n' "$base/v1/datasets/shop.latency/points" \
  -H "Authorization: Bearer $BOARD_TOKEN" \
  -H 'Content-Type: application/json' \
  --data '{"points":[
    {"x":"build-42","order":42,"y":[27.2,31.8],"meta":{"Release":"https://example.org/releases/42"}},
    {"x":"build-40","order":40,"y":[33,36]},
    {"x":"build-41","order":41,"y":[29,null]}
  ]}'
curl -fsS "$base/v1/datasets/shop.latency?limit=200"
curl -fsS "$base/v1/datasets/shop.latency?x=build-41&x=build-42"
```

Open [the chart](http://127.0.0.1:8080/?dataset=shop.latency). The three
builds appear in order. A gap in West at build 41 marks the missing value.
Repeat the POST unchanged for a `204` retry. Filling the gap changes the
tuple. Sending `{"points":[{"x":"build-41","order":41,"y":[29,34]}]}`
returns `403` with an insert-only token. It returns `204` with a recent
rewrite grant within 168 hours of first insertion or an all-history grant.
The [interactive example](https://github.com/goplus/board/issues/2/artifacts/1)
simulates these steps with embedded data.

- `POST /v1/datasets/{id}/points` accepts 1–1000 points in a single transaction,
  up to 8 MiB. A point has a unique nonempty `x` (up to 512 bytes), a number
  or `null` for every series in `y`, an optional safe integer `order` and an
  optional public object `meta` (up to 64 KiB).
- Repeating the current tuple, metadata and effective order with insert or
  rewrite permission succeeds without changing the row or extending the window.
  A change replaces the entire tuple and metadata. Omitted metadata becomes
  `{}`. Omitted order retains its previous value, or uses insertion sequence
  for a new point. Use a consistent ordering strategy within a dataset.
- `DELETE /v1/datasets/{id}/points?x=build-41` needs delete permission and
  exactly one X. It removes the point from reads and clears Y and metadata.
  The service keeps X, order and first-write time. Restoring a deleted point
  requires rewrite access within the original window or for all history,
  even for an identical payload or a different token. Deleting a missing X
  also succeeds and does not reserve a new X.
- Mutations return `204` on success. Invalid data returns `400`, an oversized
  request `413`, invalid credentials `401`, and insufficient scope `403`.
  API errors include an `error` field. Validation and permission errors that
  identify a specific point also include its zero-based `index`.
- `GET /v1/datasets/{id}` returns `{id,title,unit,series,points}` anonymously.
  Use `?limit=N` for the latest N points (default 200), or repeat `x` up to
  50 times to filter. Results are ordered oldest first with ties broken by X.

## Embed

Use one `<div data-board="…">` per chart and load the script once. Set
`data-limit` to control history and `data-base` to override the API origin
when hosting the script elsewhere. `data-type` defaults to `line`, the only
supported chart. The script scans the DOM once and requests public data
without cookies. The default limit is 200. Set `data-limit="0"` for all points.
Hover, tap or use the arrow keys to inspect a point.

When hosting the script on a CDN, set `data-base` to the Board API origin.
Omit the `/v1` suffix. Each container loads independently.

```html
<div data-board="shop.latency" data-base="https://board.example.org" data-limit="50"></div>
<script src="https://cdn.example.org/widget.js" defer></script>
```

For custom filters, pass a GET response or an equivalent object to the
renderer. Call it again to replace the chart. The host supplies the data
in display order and performs any application-specific calculations.
The example below assumes the script is loaded, the page has a
`<div id="chart"></div>`, and `data` holds the dataset response.

```js
Board.render(document.getElementById("chart"), data, {
  visible: [0, 1],
  colors: ["#1764ce", "#018372"],
  markers: ["build-40", "build-42"],
  formatX: x => x,
  formatValue: v => v.toFixed(1)
})
```

The `visible` list contains zero-based series indices. The `colors` array
uses the original series indices even when some lines are hidden. Give
`markers` up to two exact X values to label A and B. The chart keeps the
full X in the detail view even if `formatX` shortens the axis labels.
Both Y-axis ticks and point details use `formatValue`. For example, to display
milliseconds as seconds, set `data.unit = "s"` and pass
`formatValue: ms => (ms / 1000).toFixed(2)`. Repeated tick labels appear
only once. The browser uses JavaScript Number precision. The host page
provides any legend toggles and percentage calculations seen in the demo.
For updates, fetch fresh data and call `Board.render` again. The widget
does not poll or watch for new containers.

## Test

```sh
go test ./...
go vet ./...
node --test widget.test.cjs preview.test.cjs
./scripts/test-publish-release.sh
BOARD_TEST_DATABASE_URL="$BOARD_DATABASE_URL" go test -race -count=1 ./...
```

The OAuth tests use a local fake GitHub service. PostgreSQL tests, including
the full login-to-publish flow, require a development database with permission
to create isolated test schemas. They are skipped when
`BOARD_TEST_DATABASE_URL` is unset.
