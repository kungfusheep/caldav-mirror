package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func setupTestDB(t *testing.T) (*Store, func()) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	store, err := New(dbPath)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	return store, func() { store.Close() }
}

func TestNewStore(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	if store == nil {
		t.Fatal("store is nil")
	}
}

func TestNewStoreInvalidPath(t *testing.T) {
	_, err := New("/nonexistent/path/that/cannot/exist/test.db")
	if err == nil {
		t.Error("expected error for invalid path")
	}
}

func TestCalendarCRUD(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	// Create
	err := store.CreateCalendar("test-cal", "Test Calendar")
	if err != nil {
		t.Fatalf("CreateCalendar: %v", err)
	}

	// Read
	cal, err := store.GetCalendar("test-cal")
	if err != nil {
		t.Fatalf("GetCalendar: %v", err)
	}
	if cal == nil {
		t.Fatal("calendar not found")
	}
	if cal.DisplayName != "Test Calendar" {
		t.Errorf("DisplayName = %q, want %q", cal.DisplayName, "Test Calendar")
	}

	// List
	cals, err := store.ListCalendars()
	if err != nil {
		t.Fatalf("ListCalendars: %v", err)
	}
	if len(cals) != 1 {
		t.Errorf("len(calendars) = %d, want 1", len(cals))
	}

	// Not found
	notFound, err := store.GetCalendar("nonexistent")
	if err != nil {
		t.Fatalf("GetCalendar nonexistent: %v", err)
	}
	if notFound != nil {
		t.Error("expected nil for nonexistent calendar")
	}
}

func TestCalendarWithUpstreamPath(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	err := store.CreateCalendarWithUpstream("local-id", "Display Name", "upstream-path")
	if err != nil {
		t.Fatalf("CreateCalendarWithUpstream: %v", err)
	}

	path, err := store.GetUpstreamPath("local-id")
	if err != nil {
		t.Fatalf("GetUpstreamPath: %v", err)
	}
	if path != "upstream-path" {
		t.Errorf("GetUpstreamPath = %q, want %q", path, "upstream-path")
	}

	// Test fallback to ID when no upstream path
	err = store.CreateCalendar("fallback-test", "Fallback")
	if err != nil {
		t.Fatalf("CreateCalendar: %v", err)
	}
	path, err = store.GetUpstreamPath("fallback-test")
	if err != nil {
		t.Fatalf("GetUpstreamPath fallback: %v", err)
	}
	if path != "fallback-test" {
		t.Errorf("GetUpstreamPath fallback = %q, want %q", path, "fallback-test")
	}
}

func TestEventCRUD(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	// Setup calendar
	if err := store.CreateCalendar("events-cal", "Events"); err != nil {
		t.Fatal(err)
	}

	// Create event
	evt := &Event{
		UID:        "evt-001",
		CalendarID: "events-cal",
		ICSBlob:    "BEGIN:VCALENDAR\nEND:VCALENDAR",
		ETag:       "etag-001",
		Summary:    "Test Event",
		DTStart:    time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC),
		DTEnd:      time.Date(2024, 1, 15, 11, 0, 0, 0, time.UTC),
		DTStamp:    time.Now(),
	}
	if err := store.PutEvent(evt); err != nil {
		t.Fatalf("PutEvent: %v", err)
	}

	// Read
	got, err := store.GetEvent("evt-001")
	if err != nil {
		t.Fatalf("GetEvent: %v", err)
	}
	if got == nil {
		t.Fatal("event not found")
	}
	if got.Summary != "Test Event" {
		t.Errorf("Summary = %q, want %q", got.Summary, "Test Event")
	}

	// Update
	evt.Summary = "Updated Event"
	if err := store.PutEvent(evt); err != nil {
		t.Fatalf("PutEvent update: %v", err)
	}
	got, _ = store.GetEvent("evt-001")
	if got.Summary != "Updated Event" {
		t.Errorf("Summary after update = %q, want %q", got.Summary, "Updated Event")
	}

	// List by calendar
	events, err := store.GetEventsByCalendar("events-cal")
	if err != nil {
		t.Fatalf("GetEventsByCalendar: %v", err)
	}
	if len(events) != 1 {
		t.Errorf("len(events) = %d, want 1", len(events))
	}

	// Delete
	if err := store.DeleteEvent("evt-001"); err != nil {
		t.Fatalf("DeleteEvent: %v", err)
	}
	got, _ = store.GetEvent("evt-001")
	if got != nil {
		t.Error("event still exists after delete")
	}
}

func TestEventsInRange(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	if err := store.CreateCalendar("range-cal", "Range Test"); err != nil {
		t.Fatal(err)
	}

	// Create events on different days
	for i := 1; i <= 5; i++ {
		evt := &Event{
			UID:        "range-evt-" + string(rune('0'+i)),
			CalendarID: "range-cal",
			ICSBlob:    "test",
			Summary:    "Event " + string(rune('0'+i)),
			DTStart:    time.Date(2024, 1, i, 10, 0, 0, 0, time.UTC),
			DTEnd:      time.Date(2024, 1, i, 11, 0, 0, 0, time.UTC),
			DTStamp:    time.Now(),
		}
		if err := store.PutEvent(evt); err != nil {
			t.Fatal(err)
		}
	}

	// Query range that includes days 2-4
	start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	end := time.Date(2024, 1, 4, 23, 59, 59, 0, time.UTC)
	events, err := store.GetEventsInRange("range-cal", start, end)
	if err != nil {
		t.Fatalf("GetEventsInRange: %v", err)
	}
	if len(events) != 3 {
		t.Errorf("len(events in range) = %d, want 3", len(events))
	}
}

func TestOutbox(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	if err := store.CreateCalendar("outbox-cal", "Outbox Test"); err != nil {
		t.Fatal(err)
	}

	// Put event creates outbox entry
	evt := &Event{
		UID:        "outbox-evt",
		CalendarID: "outbox-cal",
		ICSBlob:    "test ics",
		DTStamp:    time.Now(),
	}
	if err := store.PutEvent(evt); err != nil {
		t.Fatal(err)
	}

	// Check outbox
	entries, err := store.GetPendingOutbox(10)
	if err != nil {
		t.Fatalf("GetPendingOutbox: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(outbox) = %d, want 1", len(entries))
	}
	if entries[0].Operation != "PUT" {
		t.Errorf("Operation = %q, want PUT", entries[0].Operation)
	}
	if entries[0].UID != "outbox-evt" {
		t.Errorf("UID = %q, want outbox-evt", entries[0].UID)
	}

	// Mark synced removes from outbox
	if err := store.MarkEventSynced("outbox-evt", "new-etag"); err != nil {
		t.Fatal(err)
	}
	entries, _ = store.GetPendingOutbox(10)
	if len(entries) != 0 {
		t.Errorf("outbox not empty after sync, has %d entries", len(entries))
	}

	// Delete creates outbox entry
	if err := store.DeleteEvent("outbox-evt"); err != nil {
		t.Fatal(err)
	}
	entries, _ = store.GetPendingOutbox(10)
	if len(entries) != 1 || entries[0].Operation != "DELETE" {
		t.Error("delete did not create DELETE outbox entry")
	}
}

func TestForeignKeyConstraints(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	// Try to create event without calendar - should fail due to FK
	evt := &Event{
		UID:        "orphan",
		CalendarID: "nonexistent-cal",
		ICSBlob:    "test",
		DTStamp:    time.Now(),
	}
	err := store.PutEvent(evt)
	if err == nil {
		t.Error("expected error when creating event with nonexistent calendar")
	}
}

func TestCTagUpdates(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	if err := store.CreateCalendar("ctag-cal", "CTag Test"); err != nil {
		t.Fatal(err)
	}

	cal1, _ := store.GetCalendar("ctag-cal")
	ctag1 := cal1.CTag

	// Add event should bump ctag
	evt := &Event{
		UID:        "ctag-evt",
		CalendarID: "ctag-cal",
		ICSBlob:    "test",
		DTStamp:    time.Now(),
	}
	if err := store.PutEvent(evt); err != nil {
		t.Fatal(err)
	}

	cal2, _ := store.GetCalendar("ctag-cal")
	if cal2.CTag == ctag1 {
		t.Error("ctag did not change after PutEvent")
	}
}

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}
