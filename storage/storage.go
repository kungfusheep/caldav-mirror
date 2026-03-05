package storage

import (
	"database/sql"
	"fmt"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Store provides local-first CalDAV storage with outbox for upstream sync.
type Store struct {
	db *sql.DB
}

// Calendar represents a calendar collection.
type Calendar struct {
	ID           string
	DisplayName  string
	UpstreamPath string // Path on upstream server (e.g., "ping-tasks" when local ID is "ping")
	CTag         string // Change tag - updates when any event changes
	Color        string
	CreatedAt    time.Time
	SyncedAt     sql.NullTime
}

// Event represents a calendar event with full ICS passthrough.
type Event struct {
	UID        string
	CalendarID string
	ICSBlob    string    // Full ICS data - source of truth
	ETag       string    // For conflict detection
	Summary    string    // Extracted for queries/display
	DTStart    time.Time // Extracted for time-range queries
	DTEnd      time.Time
	DTStamp    time.Time // For conflict resolution
	CreatedAt  time.Time
	SyncedAt   sql.NullTime
}

// OutboxEntry represents a pending operation to sync upstream.
type OutboxEntry struct {
	ID         int64
	UID        string
	CalendarID string
	Operation  string // "PUT" or "DELETE"
	ICSBlob    string // For PUT operations
	Attempts   int
	LastError  string
	CreatedAt  time.Time
}

// New creates a new Store with the given SQLite database path.
func New(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite3", dbPath+"?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=ON")
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}

	return s, nil
}

// Close closes the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	schema := `
	CREATE TABLE IF NOT EXISTS calendars (
		id TEXT PRIMARY KEY,
		display_name TEXT NOT NULL,
		upstream_path TEXT NOT NULL DEFAULT '',
		ctag TEXT NOT NULL DEFAULT '',
		color TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		synced_at DATETIME
	);

	CREATE TABLE IF NOT EXISTS events (
		uid TEXT PRIMARY KEY,
		calendar_id TEXT NOT NULL REFERENCES calendars(id) ON DELETE CASCADE,
		ics_blob TEXT NOT NULL,
		etag TEXT NOT NULL DEFAULT '',
		summary TEXT NOT NULL DEFAULT '',
		dtstart DATETIME,
		dtend DATETIME,
		dtstamp DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		synced_at DATETIME
	);

	CREATE INDEX IF NOT EXISTS idx_events_calendar ON events(calendar_id);
	CREATE INDEX IF NOT EXISTS idx_events_dtstart ON events(dtstart);
	CREATE INDEX IF NOT EXISTS idx_events_dtstamp ON events(dtstamp);

	CREATE TABLE IF NOT EXISTS outbox (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		uid TEXT NOT NULL,
		calendar_id TEXT NOT NULL REFERENCES calendars(id) ON DELETE CASCADE,
		operation TEXT NOT NULL CHECK(operation IN ('PUT', 'DELETE')),
		ics_blob TEXT,
		attempts INTEGER NOT NULL DEFAULT 0,
		last_error TEXT,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);

	CREATE INDEX IF NOT EXISTS idx_outbox_created ON outbox(created_at);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_outbox_uid_op ON outbox(uid, operation);
	`

	_, err := s.db.Exec(schema)
	return err
}

// Calendar operations

// GetCalendar retrieves a calendar by ID.
func (s *Store) GetCalendar(id string) (*Calendar, error) {
	var c Calendar
	err := s.db.QueryRow(`
		SELECT id, display_name, upstream_path, ctag, color, created_at, synced_at
		FROM calendars WHERE id = ?
	`, id).Scan(&c.ID, &c.DisplayName, &c.UpstreamPath, &c.CTag, &c.Color, &c.CreatedAt, &c.SyncedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// ListCalendars returns all calendars.
func (s *Store) ListCalendars() ([]Calendar, error) {
	rows, err := s.db.Query(`
		SELECT id, display_name, upstream_path, ctag, color, created_at, synced_at
		FROM calendars ORDER BY display_name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var calendars []Calendar
	for rows.Next() {
		var c Calendar
		if err := rows.Scan(&c.ID, &c.DisplayName, &c.UpstreamPath, &c.CTag, &c.Color, &c.CreatedAt, &c.SyncedAt); err != nil {
			return nil, err
		}
		calendars = append(calendars, c)
	}
	return calendars, rows.Err()
}

// CreateCalendar creates a new calendar.
func (s *Store) CreateCalendar(id, displayName string) error {
	return s.CreateCalendarWithUpstream(id, displayName, "")
}

// CreateCalendarWithUpstream creates a new calendar with a specific upstream path.
func (s *Store) CreateCalendarWithUpstream(id, displayName, upstreamPath string) error {
	_, err := s.db.Exec(`
		INSERT INTO calendars (id, display_name, upstream_path, ctag) VALUES (?, ?, ?, ?)
	`, id, displayName, upstreamPath, generateCTag())
	return err
}

// GetUpstreamPath returns the upstream path for a calendar (falls back to ID if not set).
func (s *Store) GetUpstreamPath(calendarID string) (string, error) {
	var upstreamPath string
	err := s.db.QueryRow(`SELECT upstream_path FROM calendars WHERE id = ?`, calendarID).Scan(&upstreamPath)
	if err != nil {
		return "", err
	}
	if upstreamPath == "" {
		return calendarID, nil // Default to local ID
	}
	return upstreamPath, nil
}

// UpdateCalendarCTag bumps the ctag for a calendar.
func (s *Store) UpdateCalendarCTag(calendarID string) error {
	_, err := s.db.Exec(`UPDATE calendars SET ctag = ? WHERE id = ?`, generateCTag(), calendarID)
	return err
}

// Event operations

// GetEvent retrieves an event by UID.
func (s *Store) GetEvent(uid string) (*Event, error) {
	var e Event
	err := s.db.QueryRow(`
		SELECT uid, calendar_id, ics_blob, etag, summary, dtstart, dtend, dtstamp, created_at, synced_at
		FROM events WHERE uid = ?
	`, uid).Scan(&e.UID, &e.CalendarID, &e.ICSBlob, &e.ETag, &e.Summary, &e.DTStart, &e.DTEnd, &e.DTStamp, &e.CreatedAt, &e.SyncedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// GetEventsByCalendar retrieves all events for a calendar.
func (s *Store) GetEventsByCalendar(calendarID string) ([]Event, error) {
	rows, err := s.db.Query(`
		SELECT uid, calendar_id, ics_blob, etag, summary, dtstart, dtend, dtstamp, created_at, synced_at
		FROM events WHERE calendar_id = ? ORDER BY dtstart
	`, calendarID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.UID, &e.CalendarID, &e.ICSBlob, &e.ETag, &e.Summary, &e.DTStart, &e.DTEnd, &e.DTStamp, &e.CreatedAt, &e.SyncedAt); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// GetEventsInRange retrieves events overlapping a time range.
func (s *Store) GetEventsInRange(calendarID string, start, end time.Time) ([]Event, error) {
	rows, err := s.db.Query(`
		SELECT uid, calendar_id, ics_blob, etag, summary, dtstart, dtend, dtstamp, created_at, synced_at
		FROM events
		WHERE calendar_id = ? AND dtend >= ? AND dtstart <= ?
		ORDER BY dtstart
	`, calendarID, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.UID, &e.CalendarID, &e.ICSBlob, &e.ETag, &e.Summary, &e.DTStart, &e.DTEnd, &e.DTStamp, &e.CreatedAt, &e.SyncedAt); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// PutEvent creates or updates an event, adding to outbox for sync.
func (s *Store) PutEvent(e *Event) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Upsert event
	_, err = tx.Exec(`
		INSERT INTO events (uid, calendar_id, ics_blob, etag, summary, dtstart, dtend, dtstamp)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(uid) DO UPDATE SET
			calendar_id = excluded.calendar_id,
			ics_blob = excluded.ics_blob,
			etag = excluded.etag,
			summary = excluded.summary,
			dtstart = excluded.dtstart,
			dtend = excluded.dtend,
			dtstamp = excluded.dtstamp
	`, e.UID, e.CalendarID, e.ICSBlob, e.ETag, e.Summary, e.DTStart, e.DTEnd, e.DTStamp)
	if err != nil {
		return err
	}

	// Add to outbox (upsert to avoid duplicates)
	_, err = tx.Exec(`
		INSERT INTO outbox (uid, calendar_id, operation, ics_blob)
		VALUES (?, ?, 'PUT', ?)
		ON CONFLICT(uid, operation) DO UPDATE SET
			ics_blob = excluded.ics_blob,
			attempts = 0,
			last_error = NULL,
			created_at = CURRENT_TIMESTAMP
	`, e.UID, e.CalendarID, e.ICSBlob)
	if err != nil {
		return err
	}

	// Bump calendar ctag
	_, err = tx.Exec(`UPDATE calendars SET ctag = ? WHERE id = ?`, generateCTag(), e.CalendarID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// DeleteEvent removes an event, adding to outbox for sync.
func (s *Store) DeleteEvent(uid string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Get calendar ID before delete
	var calendarID string
	err = tx.QueryRow(`SELECT calendar_id FROM events WHERE uid = ?`, uid).Scan(&calendarID)
	if err == sql.ErrNoRows {
		return nil // Already deleted
	}
	if err != nil {
		return err
	}

	// Delete event
	_, err = tx.Exec(`DELETE FROM events WHERE uid = ?`, uid)
	if err != nil {
		return err
	}

	// Add to outbox
	_, err = tx.Exec(`
		INSERT INTO outbox (uid, calendar_id, operation)
		VALUES (?, ?, 'DELETE')
		ON CONFLICT(uid, operation) DO UPDATE SET
			attempts = 0,
			last_error = NULL,
			created_at = CURRENT_TIMESTAMP
	`, uid, calendarID)
	if err != nil {
		return err
	}

	// Bump calendar ctag
	_, err = tx.Exec(`UPDATE calendars SET ctag = ? WHERE id = ?`, generateCTag(), calendarID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// MarkEventSynced updates the synced_at timestamp and removes from outbox.
func (s *Store) MarkEventSynced(uid, etag string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.Exec(`UPDATE events SET synced_at = CURRENT_TIMESTAMP, etag = ? WHERE uid = ?`, etag, uid)
	if err != nil {
		return err
	}

	_, err = tx.Exec(`DELETE FROM outbox WHERE uid = ?`, uid)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// Outbox operations

// GetPendingOutbox returns entries to sync, oldest first.
func (s *Store) GetPendingOutbox(limit int) ([]OutboxEntry, error) {
	rows, err := s.db.Query(`
		SELECT id, uid, calendar_id, operation, COALESCE(ics_blob, ''), attempts, COALESCE(last_error, ''), created_at
		FROM outbox
		ORDER BY created_at
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []OutboxEntry
	for rows.Next() {
		var e OutboxEntry
		if err := rows.Scan(&e.ID, &e.UID, &e.CalendarID, &e.Operation, &e.ICSBlob, &e.Attempts, &e.LastError, &e.CreatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// MarkOutboxAttempt records a failed sync attempt.
func (s *Store) MarkOutboxAttempt(id int64, errMsg string) error {
	_, err := s.db.Exec(`
		UPDATE outbox SET attempts = attempts + 1, last_error = ? WHERE id = ?
	`, errMsg, id)
	return err
}

// RemoveOutboxEntry removes an entry after successful sync.
func (s *Store) RemoveOutboxEntry(id int64) error {
	_, err := s.db.Exec(`DELETE FROM outbox WHERE id = ?`, id)
	return err
}

// OutboxCount returns the number of pending operations.
func (s *Store) OutboxCount() (int, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM outbox`).Scan(&count)
	return count, err
}

func generateCTag() string {
	return fmt.Sprintf("%d", time.Now().UnixNano())
}
