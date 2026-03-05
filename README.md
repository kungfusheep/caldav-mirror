# caldav-mirror

Local-first CalDAV proxy with upstream sync to iCloud (or other CalDAV servers).

## What it does

- Stores calendar events locally in SQLite
- Syncs to upstream CalDAV server via durable outbox
- Handles conflicts with field-level merge (DTSTAMP-based)
- Maps local calendar IDs to different upstream paths

## Usage

```bash
./caldav-mirror \
  -listen 127.0.0.1:8080 \
  -upstream https://caldav.icloud.com/PRINCIPAL_ID/calendars \
  -user your@email.com \
  -pass app-specific-password \
  -ensure-calendar local-id:upstream-path
```

Password can also be set via `CALDAV_UPSTREAM_PASS` environment variable.

## Build

```bash
go build -o caldav-mirror ./cmd/caldav-mirror/
```

## CalDAV endpoints

Standard CalDAV methods on `/{calendar-id}/`:
- `PROPFIND` - list calendars/events
- `REPORT` - calendar-query with time-range filter
- `MKCALENDAR` - create calendar (use `X-Upstream-Path` header for mapping)
- `PUT /{calendar}/{uid}.ics` - create/update event
- `GET /{calendar}/{uid}.ics` - retrieve event
- `DELETE /{calendar}/{uid}.ics` - delete event

## Storage

SQLite with WAL mode. Tables:
- `calendars` - calendar metadata and upstream path mapping
- `events` - full ICS blob (source of truth) with extracted fields for queries
- `outbox` - pending sync operations

## Limitations

- No authentication (intended for localhost-only use)
- No RRULE/recurring event expansion
- 2-way merge only (no baseline storage for true 3-way merge)
- No tests yet

## License

MIT
