# ESP32 Bridge

A Go microservice that aggregates data from multiple smart home and productivity sources into a single API for the [HomeDash](https://github.com/dzarlax/homedash) ESP32 touchscreen display.

## Why

The ESP32 has limited memory and TLS connections. Instead of making 7+ HTTPS calls to different APIs, it makes one call to Bridge. Bridge handles caching, error recovery, text sanitization, and OTA firmware delivery.

## Architecture

```
┌─────────────────────────────────────────────────┐
│                ESP32 Bridge                     │
│                                                 │
│  Fetchers (parallel, cached):                   │
│    Health Dashboard ──→ steps, sleep, HR, HRV   │
│    Todoist API ───────→ tasks                   │
│    Evening News ──────→ news headlines          │
│    Home Assistant ────→ sensors + lights         │
│    Open-Meteo ────────→ weather + forecast       │
│    Transport API ─────→ bus arrivals             │
│                                                 │
│  On-demand endpoints:                           │
│    /api/calendar ────→ Calendar Platform events │
│    /api/ha/action ───→ light toggle (+ fresh state) │
│    /api/ota/check ───→ firmware version check    │
│    /api/ota/firmware → streams firmware binary   │
└───────────────────┬─────────────────────────────┘
                    │
                    ▼
              HomeDash ESP32
```

## API Endpoints

| Endpoint | Method | Description |
|----------|--------|-------------|
| `/api/dashboard` | GET | All cached data: health, tasks, news, sensors, lights, weather, transport |
| `/api/calendar?date=YYYY-MM-DD` | GET | On-demand events for a date (Calendar Platform when configured; otherwise Home Assistant) |
| `/api/ha/action` | POST | Light toggle/on/off — returns fresh light state |
| `/api/photo-frame/v1/manifest` | GET | Prepared photo list, hashes and slide timing |
| `/api/photo-frame/v1/frames/{id}` | GET | Immutable 1024×600 RGB565 photo |
| `/api/photo-frame/v1/context` | GET | Per-display clock preferences and weather/event card metadata |
| `/api/photo-frame/v1/overlays/{render_id}` | GET | Immutable RGB565 weather or event card |
| `/api/ota/check?v=X.Y.Z` | GET | Compares version against latest GitHub Release |
| `/api/ota/firmware` | GET | Proxies firmware binary from GitHub Release |
| `/api/notice/v1/publish` | POST | Voice-gateway notice cards (bearer: voice publisher token) |
| `/api/notice/v1/current` | GET | Active notice cards for the display, best first, relative expiry |
| `/health` | GET | Server health check with uptime |

`/api/calendar` keeps its JSON array response and adds the optional
`X-HomeDash-Calendar-State` header with `complete` or `partial`. Older firmware
can ignore the header; clients that track calendar completeness can use it to
avoid treating a partial or empty result as a complete free day.

Native endpoints require exactly one nonempty `X-API-Key` header. Query-only
credentials return 401. Even with a valid header, a `key` query parameter
(including an empty or encoded name) returns 400 `query_key_not_supported`.
Device sync and probe follow the same rule. Managed displays send `X-Device-ID` for
profile routing; overlay context and image requests require it. The `/health`
endpoint is public. Administrative APIs use their separate session/CSRF flow.

## Configuration

All configuration is via environment variables:

### Required

| Variable | Description |
|----------|-------------|
| `API_KEY` | Authentication key for all API endpoints |

### Data Sources (all optional — only enabled if configured)

| Variable | Default | Description |
|----------|---------|-------------|
| `HEALTH_BASE_URL` | | Health Dashboard URL (e.g. `http://health-receiver:8080`) |
| `HEALTH_API_KEY` | | Health Dashboard API key |
| `HEALTH_CACHE_TTL` | `300` | Cache TTL in seconds |
| `TODOIST_TOKEN` | | Todoist API bearer token |
| `TODOIST_CACHE_TTL` | `60` | Cache TTL in seconds |
| `NEWS_BASE_URL` | | Evening News API URL |
| `NEWS_LIMIT` | `5` | Max news items |
| `NEWS_SINCE_HOURS` | `24` | News recency window |
| `NEWS_CACHE_TTL` | `900` | Cache TTL in seconds |
| `HA_BASE_URL` | | Home Assistant URL (e.g. `https://ha.example.com`) |
| `HA_TOKEN` | | Home Assistant long-lived access token |
| `HA_SENSORS` | | Comma-separated sensor entity IDs |
| `HA_LIGHTS` | | Comma-separated light entity IDs |
| `HA_CLIMATES` | | Comma-separated climate entity IDs allowed on the display |
| `HA_CACHE_TTL` | `120` | Cache TTL in seconds |
| `CALENDAR_PLATFORM_BASE_URL` | | Calendar Platform public base URL; enable together with token and IDs |
| `CALENDAR_PLATFORM_TOKEN` | | Calendar Platform <code>READ_ONLY_TOKEN</code> used only for cached events |
| `CALENDAR_PLATFORM_IDS` | | Comma-separated canonical calendar IDs, in display colour order |
| `CALENDAR_TIME_ZONE` | `Europe/Belgrade` | IANA timezone used to select a calendar day and display its times |
| `WEATHER_LAT` | `44.82` | Latitude for Open-Meteo |
| `WEATHER_LON` | `20.46` | Longitude for Open-Meteo |
| `WEATHER_TZ` | `Europe/Belgrade` | Timezone for Open-Meteo |
| `WEATHER_CACHE_TTL` | `1800` | Cache TTL in seconds |
| `TRANSPORT_BASE_URL` | | Transport API URL |
| `TRANSPORT_STOPS` | | Comma-separated stop IDs |
| `TRANSPORT_CACHE_TTL` | `30` | Cache TTL in seconds |

### OTA Firmware Updates

| Variable | Description |
|----------|-------------|
| `OTA_GITHUB_REPO` | GitHub repo for firmware releases (e.g. `dzarlax/homedash`) |
| `OTA_GITHUB_TOKEN` | GitHub token (optional, for private repos) |
| `OTA_MIGRATE_BRIDGE_URL` | New Bridge URL for device migration (optional) |

Bridge auto-detects the latest GitHub Release and serves `firmware.bin` to the ESP32. No manual version/URL management needed.

### Server

| Variable | Default | Description |
|----------|---------|-------------|
| `LISTEN_ADDR` | `:8090` | Listen address |
| `FETCH_TIMEOUT` | `5` | Per-fetcher timeout in seconds |

## Deployment

### Docker Compose

```yaml
services:
  esp32-bridge:
    image: ghcr.io/dzarlax/esp32-bridge:latest
    restart: unless-stopped
    env_file: .env
    networks:
      - traefik
      - infra
```

The image is built and pushed automatically on every commit to `main`.

### Text Sanitization

All text from external APIs is sanitized before sending to the display. Characters outside the supported font ranges (Basic Latin, Latin-1 Supplement, Cyrillic) are replaced with `?` to prevent missing-glyph squares on the ESP32 screen.

## Development

```bash
go build ./...          # Build
go run cmd/server/main.go  # Run locally
```

## Related

- [HomeDash](https://github.com/dzarlax/homedash) — ESP32 display firmware that consumes this API
- [Health Dashboard](https://github.com/Dzarlax-AI/health_dashboard) — Apple Health data ingestion, readiness scoring, web UI and MCP server
- [Evening News](https://github.com/Dzarlax-AI/evening-news) — AI-powered news aggregator with summaries and categorization
- [City Dashboard](https://github.com/dzarlax/city-dashboard) — Belgrade/Novi Sad/Niš public transit: schedules, routes, and real-time arrivals where available

## Photo frame

The photo frame API is disabled by default. Set `PHOTO_FRAME_ENABLED=true` and
`PHOTO_FRAME_SOURCE=fixture` to test synthetic images. `none` reports the source
as unavailable; it does not read local image files. Optional settings are
`PHOTO_FRAME_IDLE_SECONDS` (30–3600, default 300),
`PHOTO_FRAME_INTERVAL_SECONDS` (15–3600, default 60),
`PHOTO_FRAME_MAX_STALE_SECONDS` (60–3600, default 900), and
`PHOTO_FRAME_CACHE_FRAMES` (16–32, default 32). JPEG, PNG and WebP source images are
bounded to 20 MiB and 24 megapixels; unknown embedded color profiles are rejected. The exact standard libvips
sRGB and Display P3 JPEG profiles are recognized; P3 pixels are converted to
sRGB before RGB565 quantization. The fixture is for local integration testing only.

The authenticated `/api/photo-frame/v1/manifest` describes prepared frames;
`/api/photo-frame/v1/frames/{id}` returns immutable 1024×600 RGB565 little-endian
pixels. After EXIF orientation, photos use a centered cover crop when it removes
at most 10% of their area. Otherwise, the complete sharp photo is centered over
a blurred, dimmed cover copy of itself. Each frame contains one photo, without
stretching. Background blur runs at 128×75 before smooth enlargement; foreground
colors and sharpness are preserved.
Full-photo decoding and composition run in a background worker. Small information
cards are rendered on demand and cached.

Managed displays can independently enable `show_clock`, `show_weather`, and
`show_event` in photo settings; omitted values default to true. With all three
false, photos have no overlays. Photo pixels do not depend on clock visibility;
there is no full-width shading behind the local clock. The device-scoped
`GET /api/photo-frame/v1/context` returns clock preferences and up to two
weather and next-event blocks. `GET /api/photo-frame/v1/overlays/{render_id}`
returns the corresponding RGB565 little-endian pixels. The display updates
clock/date locally and polls context once per minute while the frame is visible.
Changing card content or visibility preserves photo order and the slide timer.
Both routes require `X-API-Key` and `X-Device-ID`, use `no-store`, and leave the existing manifest
and frame endpoints available. Weather and event blocks expire after 30 and 5
minutes respectively, measured from fresh source data, or earlier at an event
transition. The event is the ongoing timed meeting or the next one within 24
hours in the selected calendars, independently of the dashboard date selection;
all-day events are excluded. Weather is checked at most once every five minutes.
Partial calendar results use only explicitly ready, non-stale sources and label the resulting event card
as coming from available calendars. The Go Regular font
used for card text is distributed with `golang.org/x/image` under the Go BSD
license.

Weather cards are at most 236×200 pixels and event cards 480×112. Metadata includes
SHA256, placement and expiry; images are private, per-display and sent with
`Cache-Control: no-store`. The firmware retains valid cards on a transient error
and hides them after expiry. Older firmware can keep using the original photo
manifest/frame routes. The web panel explains when firmware lacks `photo_overlay`.

Manual start remains in the web panel. HomeDash v1.0.27 removes the photo-frame
action and its loading/status text from the Home tab.

### Adaptive styling (HomeDash v1.0.28)

The adaptive implementation adds `overlay_context_version: 2` to the v1
manifest and provides `GET /api/photo-frame/v2/context?frame_id=<id>` and
`GET /api/photo-frame/v2/overlays/{render_id}`. Both require the existing API
key and device ID. Context and pixel data are bound to a currently borrowable
prepared frame and device. Older clients continue to use v1.

Weather and event patches contain the matching photo pixels and adaptive text;
the clock remains local and receives an optional matching background patch.
Each region independently chooses a light or dark tone, and busy regions use a
local blurred tint and thin rounded contour. The source refresh cadence and
visibility settings remain the same. Physical-device memory and long-running Wi-Fi acceptance remain separate from
server and simulator checks.

### Immich album source

Set `PHOTO_FRAME_SOURCE=immich` with `PHOTO_FRAME_ENABLED=true` and configure:

```env
IMMICH_BASE_URL=https://photos.example.com
IMMICH_ALBUM_ID=your-album-uuid
IMMICH_API_KEY_FILE=/run/secrets/immich-api-key
```

Mount the key as a read-only private regular file (mode 0400 or 0600, readable
by the Bridge process). Do not put the key in Git, the display, command-line
arguments or logs. Only the selected album is queried. This is an application
restriction: a user's Immich API key may still have access to other albums.
Use a dedicated key with only the read permissions needed for the album,
metadata search and preview access. Verify these permissions on the installed
Immich version before deployment; do not grant write/delete or original-download
permissions for the photo frame.

The adapter targets Immich 3.3.5: it verifies the album, searches its images
using `filter.albumIds.any` and cursor pagination, and fetches edited previews
when available. It rejects redirects, missing configuration, unexpected schemas,
cyclic pagination and albums exceeding 5000 entries. It does not fall back to
the whole library or original media. Preview bodies are limited to 20 MiB and
24 megapixels; JSON pages are limited to 4 MiB. Only the pinned libvips sRGB/Display P3 JPEG profiles are supported; all other
embedded profiles remain rejected. Test real preview formats before switching from the fixture.

Removing an asset or changing its revision revokes its old cached frame ID
after the next successful source refresh. Authorization denial clears the
cache immediately for new requests. In-flight transfers finish from their
borrowed bytes. A transient source failure permits existing cached frames only
within `PHOTO_FRAME_MAX_STALE_SECONDS` of the last successful listing; requests
do not extend that period. A frame already displayed may remain until the
display receives the next manifest or reaches its stale deadline.

Keep `PHOTO_FRAME_SOURCE=fixture` until album access, preview rendering, service
health and the physical display have been accepted. Rollback uses the previous
pinned image/configuration and fixture source; no Immich media is modified.

### Web settings panel

The optional `/settings/` panel controls the display, photo frame, data sources,
network, updates, and diagnostics. It is a React/TypeScript app compiled into the
same Bridge binary and Docker image. Enable it explicitly with `ADMIN_ENABLED=true`;
existing deployments keep the panel disabled until configured.

One Bridge supports up to eight registered displays. Connections and credentials
for Immich, Home Assistant and other upstream services are shared. Each display
has its own screen preferences, photo album and placement, source selections,
network settings, status and command queue. The device selector lists actual
registrations; a new display appears after its first authenticated settings sync.
Changing shared connections explicitly affects every display using that service.

The web panel supports Russian, English and Serbian Latin. Its language selector
is independent of the per-display language in Screen settings. Browser choice is
saved locally, defaulting to Russian; device language is synchronized and saved
by each capable firmware. User-created names, events, albums and service content
are preserved. Firmware without the `locale` capability cannot change its language.
The v3 state migration and private, non-overwriting rollback export are documented
in [settings-contract.md](docs/settings-contract.md#localization-and-persistent-compatibility).

Managed firmware generates a stable `device_id` in a separate NVS namespace and
sends `X-Device-ID` on all native API requests. The identity survives preferences
reset, reboot and network changes. Unknown identities must sync before reading
managed data. Reads without `X-Device-ID` keep the default environment configuration
(the API-key header is still required);
when administration is disabled, native API behavior remains compatible.

The panel supports either or both independent authentication methods:

- Standalone administrator password: mount a private verifier file and set
  `ADMIN_PASSWORD_HASH_FILE`. The browser receives an opaque session cookie,
  not the display's API key. Generate the verifier without putting a password
  in command arguments or shell history, for example:

  ```sh
  mkdir -p secrets
  chmod 700 secrets
  python3 -c 'import getpass,sys; sys.stdout.write(getpass.getpass("Admin password: "))' | go run ./cmd/admin-password -out secrets/admin-password-hash
  ```

  The output is a salted PBKDF2-SHA256 verifier (600,000 iterations), mode 0600.
  Mount it read-only at `/run/secrets/admin-password-hash` and set that path in
  `ADMIN_PASSWORD_HASH_FILE`. Keep `secrets/` outside Git. The image also includes
  `/app/admin-password` for deployments without a Go installation.
- Optional Cloudflare Access: set `ADMIN_CF_TEAM_DOMAIN` (the team's
  `https://…cloudflareaccess.com` URL), `ADMIN_CF_AUDIENCE`, and comma-separated
  `ADMIN_CF_EMAILS`. Bridge checks signature, issuer, audience, expiry and the
  email allowlist on the origin. A forged identity header is insufficient.
  To keep password and Access login independent, protect only
  `/api/admin/v1/auth/cloudflare` in Access and disable its Cookie Path Attribute.
  Bridge validates the signed Access application JWT from the assertion header or
  the HttpOnly `CF_Authorization` cookie on every Access session request. The
  callback creates the admin session and returns to `/settings/`. Native device
  endpoints keep their existing authentication. Password-only installations need
  no Cloudflare.

Set `ADMIN_BASE_URL` to the exact externally visible origin (HTTPS in production).
`http://127.0.0.1:<port>` and other loopback origins are supported for local tests.
Browser writes require a session, exact Origin, and a CSRF token; the device API
key does not grant administrator access. When enabled without a complete valid
authentication method, startup fails closed.

The Compose definition mounts `./data:/data`. `ADMIN_STATE_DIR` must be a private
mode-0700 directory on that persistent volume; state files are mode 0600. They
contain sensitive configuration and must stay out of Git, diagnostics, and
ordinary backups intended for sharing. Environment values and mounted secrets
provide initial defaults; UI overrides are stored separately with versioned,
atomic writes. The panel never overwrites the VPS `.env` or original secret files.
Back up the private state directory before changing deployment storage.

Server changes take effect after validation and persistence. Device changes show
as pending until managed firmware confirms the applied revision; disconnected
or legacy firmware is not reported as configured. The existing NVS Bridge API
key represents fully trusted displays belonging to one owner, including sync and existing Home
Assistant commands. This is not multi-owner isolation: a compromised shared key
can impersonate another display. Do not distribute it as a read-only token. No device keys,
provider tokens or Wi-Fi passwords are returned by administrative reads.

The panel configures one shared Immich endpoint and read-only key, with a separate
album UUID for each display. Managed frame caches are bounded to 16 frames per
display and image decoding uses one global slot; identical upstream fetches reuse
a cache keyed by their effective configuration. Google Photos
is explicitly unavailable until its adapter and production API access exist.
Brightness is unavailable until the hardware advertises support. Photo placement
supports adaptive crop with an adjustable threshold, full-photo blurred background,
and cover; rendering options and source changes invalidate the prepared frames.
The illustration in the panel is a sample preview, not a private photo download.

Build and check locally:

```sh
cd web
npm ci
npm run typecheck
npm test
npm run build
cd ..
go test ./...
go test -race ./internal/adminauth ./internal/settings ./internal/management ./internal/photoframe
go vet ./...
go build -tags webassets ./cmd/server
```

The CI and Docker builds produce the frontend before the embedded Go binary.
Without the `webassets` tag a developer build can serve `web/dist`; if the frontend
has not been built it returns 503 rather than a blank or placeholder panel.
The device protocol and safe network/command lifecycle are documented in
[settings-contract.md](docs/settings-contract.md). Firmware publication and a
real device update remain separate release actions.

### Persistent photo information layer (HomeDash v1.0.29)

Bridge advertises `scene_context_version: 3` alongside
`overlay_context_version: 2` for released HomeDash v1.0.28. V3 clients request
`/api/photo-frame/v3/context` and `/api/photo-frame/v3/overlays/{render_id}`
with the existing API key and device ID. The context and cached cards are
independent of photo identity. Weather and event cards contain only text and
art in straight-alpha BGRA byte order (`argb8888-le-straight`, four bytes per
pixel); the device draws the panel backgrounds and the clock. The clock and
event share the lower edge at y=576. IDs are scoped to device, style, geometry
and content; refresh cadence and expiry remain unchanged. This behavior requires HomeDash v1.0.29 or newer; physical-device memory and
long-running Wi-Fi acceptance remain separate from server and simulator checks.

### Native photo info block and captions (HomeDash v1.0.48)

The manifest additionally advertises `info_context_version: 4` (the v3 keys stay,
so older firmware keeps the v3 scene). V4 clients request
`/api/photo-frame/v4/context` with the same API key, device ID and device binding.
It carries data, not rasters: `clock` (as in v3), `weather`
(`temp`, `code`, `is_day`, localized `condition`, optional `min`/`max`,
`expires_at`) and `event` (`title`, `start`, `end`, `partial`, `expires_at`), each
`null` when hidden, disabled or expired. Selection, hold and expiry follow the v3
scene rules. The display draws one glass block bottom-left and computes the
countdown itself.

Manifest frames may carry `meta: {"taken": "YYYY-MM-DD", "place": "…"}` from
Immich (`localDateTime`, then EXIF city, state or country); a pair keeps only the
facts both photos share. Text sent to the display (titles, places, conditions) is
folded to the firmware font coverage: marks the fonts lack are dropped
(`Göreme` → `Goreme`), typographic quotes become ASCII, other characters are removed.

## License

MIT

### Home settings and source catalogs

Bridge supports per-display Home favorites, read-only album, calendar, and Home Assistant entity catalogs, persistent OTA attempt history, and capability-gated brightness settings and preview commands. Native Home favorites and detailed OTA reporting require HomeDash v1.0.30 or newer. Brightness requires a calibrated and supported device; hardware behavior and physical acceptance remain unverified.

The admin-only Home Assistant catalog uses the shared saved URL and token to fetch entity IDs, friendly names, domains, and availability. It does not expose state values, attributes, history, or credentials. Entity selection is saved explicitly with the display's settings revision. The selector and Bridge reject newly added light or climate IDs that exceed the firmware's entity-ID buffer; existing saved IDs remain intact. Removing a selected light or climate entity used by a favorite requires resolving that favorite before saving. Catalogs use only saved shared connections and credentials and do not expose photo previews or calendar events.

OTA history records device-reported results, while a timeout is unknown rather than a failure. The panel reports a version as current only when the display's heartbeat is fresh; offline versions are shown as last known. A matching live version observation does not rewrite an uncertain OTA attempt.

Rollback requires a private, verified backup of the complete Bridge settings state made before this version writes it. Earlier Bridge versions decode stored JSON strictly and cannot safely read state containing the new optional fields; restoring that backup also restores the settings, credentials, revisions, and command state it contained at backup time. Do not overwrite newer state without accounting for those changes.

### Backlight command feedback (HomeDash v1.0.34)

A validated sync response advertises `backlight_report_version: 1`. Firmware
sends the optional `backlight_report` only after this negotiation; a changed
Bridge URL/key, reboot, or HTTP 400 withdraws support. The report describes the
last acknowledged I²C command, output certainty, reference/preview/restore/error
phase, last test/return commands, and monotonic sample/deadline milliseconds.
It does **not** measure luminance. Values are driver command units, not percent
brightness. Reports are validated and scoped to a display and boot; older
snapshots within the same boot are rejected. Status is held in memory only;
missing reports and new unknown boots clear previous observations.

The Screen → Brightness section shows this feedback even before calibration.
An offline device, failed settings read, invalid timestamp, or response older
than 20 seconds makes the current value unknown. The last successful command
remains historical. The estimated countdown never confirms restoration: the
panel waits for a fresh restored report. Feedback is available in Russian,
English, and Serbian Latin and uses existing polling intervals.

Diagnostic firmware offers local-only, explicit 20-second tests at commands 40
and 70, each returning to the user-accepted reference 50. This does not enable
the calibrated brightness capability, arbitrary remote PWM, or automatic night
dimming. Deploy this Bridge before the negotiated firmware; older peers keep
working without the new feedback. This extension adds no persistent-state
migration; the rollback caveat above concerns earlier settings features.

HomeDash v1.0.35's diagnostic comparison candidate remains compatible with
`backlight_report` v1: sequential steps and commands 1…97 are accepted, and a
restored report retains the last candidate with acknowledged return command 50.
Locally selected bright/dim endpoints are not transmitted as current hardware
state or automatically applied settings. Existing panel reports remain read-only;
this workflow adds no server-side calibration command or persistent-state schema.


### Day/night brightness selection

On supported HomeDash v1.0.36 devices, **Screen → Brightness** offers a temporary
candidate slider. Observe the physical screen, choose **Use during day** or
**Use at night**, then save the draft and schedule after restoration. Both levels
start unset; night dimming needs both explicitly chosen. The scale is normalized,
not measured light output. Resetting levels returns the device to its accepted
reference. The display itself shows only preview status and a restore action.

The panel coalesces slider changes, keeps one request in flight, and enables
selection only for the latest matching command acknowledgement and a fresh known
preview report. Offline, expired, failed or uncertain commands never select a
level or retry automatically. The device owns the 20-second inactivity restore
and two-minute maximum session. Persisted schedules execute locally offline.

`backlight_control_version: 1` negotiates `backlight_begin` / `backlight_adjust`;
legacy preview remains a one-shot action. Old peers retain their original
capability limit; this Bridge accepts up to 24. No persistent settings schema
migration is needed, but back up state before rollback because stored new command
actions cannot be read by older versions. Deployment and real-device acceptance
are separate from local tests.


### Calendar diagnostics and Summary freshness

Calendar responses keep their existing event-array contract and
`X-HomeDash-Calendar-State: complete|partial`. The optional
`X-HomeDash-Calendar-Reason` distinguishes `cache_stale` from generic incomplete
results without overriding the upstream `complete=false` signal. A ready source
can still have overdue cached data. All-day events keep an exclusive end date;
DST and the configured calendar timezone determine the requested day window.

The authenticated per-device `GET /api/admin/v1/devices/{id}/calendar-status`
returns the saved selection's source states and reasons, without event content.
The Calendar settings panel checks this explicitly and resolves names through the
existing catalog. These GETs do not trigger provider sync or send invitations.
Sources expose nullable UTC `last_success_at` and `next_sync_at`, nullable
`coverage_complete`, and an optional safe `error_code`. Older upstreams without
these fields remain supported; unknown timestamps are not presented as fresh.
The panel formats dates in the browser timezone. A future next-sync time is a
normal schedule; a future last-success time is flagged as possible clock skew.
Allowed error codes are `transient`, `rate_limited`, `auth`, `permission`,
`unsupported`, and `protocol`; provider error text is never returned here.

Completeness is downgraded for missing selected sources, non-ready/stale sources,
explicitly incomplete coverage, or source errors. Partial photo-frame events are
restricted to selected, ready, explicitly fresh sources without explicit coverage
failure or error. Legacy absent coverage remains compatible. No eligible event
clears the old event card; partial events retain the available-calendars caption.

Dashboard responses add `sections` entries with `state` and, on success,
`age_seconds` measured from the exact acquired/cached payload. Cache hits never
reset acquisition age. Disabled services differ from failed requests and
successful empty arrays. Existing top-level sections remain compatible.
Health adds an explicit `present` map, including an empty object when no metrics
exist; missing/null metrics and absent readiness scores are distinct from zero.
HomeDash v1.0.37 uses these fields to retain previous successful values on errors
and render loading/empty/disabled/missing states honestly.

Validation covers stale/partial reasons, selected-device admin auth, DST/all-day
mapping, cache acquisition age, missing metrics and frontend status checks. No
persistent settings migration, credential changes or notification writes are
introduced. Production deployment is separate from this local candidate.

### OTA terminal state and device observation

After a successful image write, firmware reports `rebooting`. Terminal success
clears the pending target and active stage; Bridge also normalizes legacy
successful history entries. Failed/unknown attempts keep only a historical stage
label, never an active progress indicator. An uncertain attempt is not rewritten
as success merely because the target version is later observed.

`tools/device_soak.py` provides bounded read-only observation with incremental
private JSONL and a summary. It cannot restart or flash a device, and its result
is separate from physical acceptance. See [the device acceptance checklist](docs/device-acceptance-checklist.md)
for three supervised restarts, a 24-hour run, and day/night checks.

### Notice cards (voice gateway)

The voice gateway publishes short-lived reminder cards ("meeting in 10 minutes")
with `POST /api/notice/v1/publish`, following the gateway's notice display
protocol v1. It authenticates with `Authorization: Bearer` set to
`VOICE_PUSH_PUBLISHER_TOKEN` (the gateway's `display_token`); the optional
`NOTICE_PUBLISHER_TOKEN` adds a second token valid only for this path. Without
either token both notice endpoints answer 404.

- Body: JSON, at most 4 KiB, `Content-Type: application/json`, unknown fields ignored.
- Active cards are idempotent by `notice_id`: a retry with equal content changes
  nothing; changed content replaces the card in place and bumps its `rev`.
- `cleared` removes the card and is remembered for at least 24 h (or until the
  card's `expires_at`), so a late `active` for that id is a no-op. Clearing an
  unknown id and publishing an already expired card both answer 204.
- If no display has polled `GET /api/notice/v1/current` within 60 s the Bridge
  answers an `active` card with 503, so the gateway keeps retrying until expiry.
  Bad input is 400/413/415/422; error bodies never echo notice text.
- Text is personal data: memory only, never logged, dropped at `expires_at`
  (capped at 48 h). At most 32 cards are held; the least urgent, oldest is
  evicted first. A Bridge restart drops all cards.

The display polls `GET /api/notice/v1/current` (`X-API-Key`) every 10 s and gets at
most four cards, most urgent then newest, each with `rev` and `expires_in_ms`
(relative, so the display enforces expiry with its own monotonic clock).

### Pairing rollback guard

When voice pairing is disabled, the server refuses to start the legacy voice hub if any voice pairing state, origin, key, TLS, or enabled migration configuration remains. This conservative guard also blocks configurations where the durable managed state cannot be read. Existing installations with no pairing configuration retain their original startup behavior. Re-enabling the pairing configuration is the safe way to preserve the durable managed mode after an operational rollback.

The guard cannot detect a previous pairing installation if all external pairing configuration markers are removed, or if an older server binary that predates this guard is started. Removing those markers or downgrading the binary while legacy credentials remain can reactivate the legacy bearer; avoid that rollback and remove legacy credentials before any such change.
