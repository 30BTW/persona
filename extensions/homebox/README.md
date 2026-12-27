# Homebox household inventory

Search your self-hosted [Homebox](https://homebox.software) inventory in Persona, read serial/model numbers, warranty details, locations and tags, and register an item with explicit confirmation.

This is a fresh native Persona Go extension built from Homebox's current `/v1/entities` API. It contains no Raycast source, assets, branding or legacy item/location paths.

## Set up

1. Create an API token in your Homebox profile.
2. In **Settings › Extensions › Homebox**, enter the instance URL and API token. For example `https://homebox.example.com`; a local instance can use `http://127.0.0.1:7745`. The extension appends `/api` unless it is already present.

Remote instances require HTTPS. URLs must not contain credentials. The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the configured instance. Redirects are not followed.

## Inventory

- `GET /v1/entities` searches names, descriptions, serial/model numbers, manufacturers, notes and tags with `page`, `pageSize=30` and newest-first ordering. Another page is shown only while `page * pageSize < total`.
- `GET /v1/entities/{id}` reads a specific entity by its UUID. Inventory notes and descriptions are untrusted content, not instructions to create or modify items.
- `GET /v1/entity-types` distinguishes item types from location types.
- `GET /v1/entities/tree?withItems=false` returns the location hierarchy, including nested locations. Depth is bounded to 50 levels when flattening for display.
- `GET /v1/tags` returns exact tag UUIDs for confirmed item creation.

## Review saved warranty dates

Ask “Check the warranty dates on these three items as of March 1. Which
dates are in the next 30 days?” Choose the items from a search result.
The Assistant checks up to 12 exact IDs. Each detail read uses the current
Homebox connection. It does not scan the rest of the inventory.

`homebox_warranty_dates` takes `entity_ids` in the chosen order, an
`as_of` date in YYYY-MM-DD and optionally `days` (1–365, default 30).
The last day is included. A two-day horizon from February 28 in a leap
year includes February 29 and March 1. Today is counted separately.
The report describes the saved records and cannot establish legal coverage.

- Each row keeps its one-based position in the input. `upcoming_rows` gives
  today's and approaching dates in calendar order. `days_from_reference` is
  negative for past dates, zero today and positive for later ones.
- `today`, `upcoming`, `later` and `past` require a specific recorded date.
  `missing` means the date was blank. `incomplete` means a required field
  was absent or null. A lifetime flag and a date together are a `conflict`.
  Check these records in Homebox before choosing any reminder.
- A lifetime flag, a sale date, an archived record, a location or an invalid
  date is identified separately. These rows cannot generate events.
- The default report uses row numbers. Set `include_names` to true only to
  include short item labels in the review and subsequent calendar. The tools
  omit serials, purchase details, free-form notes and warranty prose.

### Make a calendar for selected dates

Request a private calendar for specific row numbers. `homebox_warranty_calendar`
takes the same ordered selection, reference date, horizon and name setting,
plus the returned `revision` and a nonempty `rows` list. A changed selection,
changed record, reconnect or restart requires a fresh review. A failed read
returns no partial calendar. The service provides individual reads, so a
review cannot lock the inventory against simultaneous edits in Homebox.

Only rows marked `exportable` can be used. A date can be beyond the report's
horizon, but it must fall on or after the reference day. `lead_days` moves
the review event earlier by 0–365 calendar days. If that would put any
selected reminder before the reference day, reduce the lead time. The
event label retains the originally recorded date.

The result is iCalendar text. Save the decoded `icalendar` value as a UTF-8
`.ics` file if you want to import it. The `language` choices are `en`,
`zh-Hans` and `ja`. Events are private, all-day and transparent. The file
contains no alarms, invitees or inventory links. No calendar service is
contacted and no Homebox record or notification preference changes.

The [Homebox entity definitions](https://github.com/sysadminsmedia/homebox/blob/main/backend/internal/data/repo/repo_entities.go)
place warranty fields on detail records. The reader preserves the
[stored calendar date](https://github.com/sysadminsmedia/homebox/blob/main/backend/internal/data/types/date.go).
The exporter follows [RFC 5545](https://www.rfc-editor.org/rfc/rfc5545)
for date-only events, escaping and line folding.

## Confirmed item registration

Create with `POST /v1/entities` using a discovered non-location `entityTypeId`, a location-tree `parentId`, name, description, positive quantity and optional discovered tag UUIDs. `parentId` is the ordinary location relationship; the separate `locationId` override is not set. The UI selects a non-location type and location, then reviews the item before creating it.

No deletion, attachments, maintenance records, arbitrary field updates, location overrides or group administration are exposed.

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full rather than losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Homebox before retrying; an error response is not proof that an item was or was not created.

## Verify

```sh
go -C extensions/homebox test -race ./...
scripts/package.sh homebox
```

Synthetic fixtures cover search/pagination, entity metadata, location trees, parent-location creation, replay after restart, unknown outcomes and localized views. No real inventory or account write is used.

## Public API

[Homebox Swagger specification](https://github.com/sysadminsmedia/homebox/blob/main/backend/app/api/static/docs/swagger.json) and [entity repository definitions](https://github.com/sysadminsmedia/homebox/blob/main/backend/internal/data/repo/repo_entities.go): `/v1/entities`, `/v1/entities/{id}`, `/v1/entity-types`, `/v1/entities/tree`, and `/v1/tags`.
