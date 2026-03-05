package caldav

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/petegriffiths/caldav-mirror/storage"
)

func setupTestHandler(t *testing.T) (*Handler, func()) {
	t.Helper()
	store, err := storage.New(":memory:")
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	handler := NewHandler(store, nil) // No syncer for tests
	return handler, func() { store.Close() }
}

func TestValidatePathSegment(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"valid-id", true},
		{"calendar123", true},
		{"my_calendar", true},
		{"", false},
		{".", false},
		{"..", false},
		{"../etc", false},
		{"foo/bar", false},
		{`foo\bar`, false},
		{"normal", true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := validatePathSegment(tt.input)
			if got != tt.want {
				t.Errorf("validatePathSegment(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestPathTraversalProtection(t *testing.T) {
	handler, cleanup := setupTestHandler(t)
	defer cleanup()

	paths := []string{
		"/../../../etc/passwd.ics",
		"/..%2f..%2fetc/passwd.ics",
		"/calendar/../../../etc/passwd",
		"/./hidden/path.ics",
		"/calendar/../../secret.ics",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest("GET", path, nil)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			// Should get 400 Bad Request or 404 Not Found, not 200
			if w.Code == http.StatusOK {
				t.Errorf("path %q returned 200 OK, expected error", path)
			}
		})
	}
}

func TestOptions(t *testing.T) {
	handler, cleanup := setupTestHandler(t)
	defer cleanup()

	req := httptest.NewRequest("OPTIONS", "/", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("OPTIONS returned %d, want 200", w.Code)
	}
	if dav := w.Header().Get("DAV"); dav == "" {
		t.Error("missing DAV header")
	}
}

func TestPropfindRoot(t *testing.T) {
	handler, cleanup := setupTestHandler(t)
	defer cleanup()

	req := httptest.NewRequest("PROPFIND", "/", nil)
	req.Header.Set("Depth", "0")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusMultiStatus {
		t.Errorf("PROPFIND / returned %d, want 207", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "xml") {
		t.Errorf("Content-Type = %q, want xml", ct)
	}
}

func TestMkcalendarValidation(t *testing.T) {
	handler, cleanup := setupTestHandler(t)
	defer cleanup()

	// Valid calendar creation
	req := httptest.NewRequest("MKCALENDAR", "/test-calendar", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Errorf("MKCALENDAR valid returned %d, want 201", w.Code)
	}

	// Invalid path with traversal
	req = httptest.NewRequest("MKCALENDAR", "/../invalid", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code == http.StatusCreated {
		t.Error("MKCALENDAR with traversal should not succeed")
	}

	// Duplicate calendar
	req = httptest.NewRequest("MKCALENDAR", "/test-calendar", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("MKCALENDAR duplicate returned %d, want 405", w.Code)
	}
}

func TestPutEventValidation(t *testing.T) {
	handler, cleanup := setupTestHandler(t)
	defer cleanup()

	// Create calendar first
	req := httptest.NewRequest("MKCALENDAR", "/events-cal", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// Valid event
	ics := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:test-event\r\nDTSTAMP:20240115T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	req = httptest.NewRequest("PUT", "/events-cal/test-event.ics", strings.NewReader(ics))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Errorf("PUT valid event returned %d, want 201", w.Code)
	}

	// Invalid ICS
	req = httptest.NewRequest("PUT", "/events-cal/bad.ics", strings.NewReader("not valid ics"))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("PUT invalid ICS returned %d, want 400", w.Code)
	}

	// Path traversal attempt
	req = httptest.NewRequest("PUT", "/events-cal/../secret.ics", strings.NewReader(ics))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code == http.StatusCreated {
		t.Error("PUT with path traversal should not succeed")
	}
}

func TestGetEvent(t *testing.T) {
	handler, cleanup := setupTestHandler(t)
	defer cleanup()

	// Create calendar and event
	req := httptest.NewRequest("MKCALENDAR", "/get-cal", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	ics := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:get-test\r\nSUMMARY:Get Test\r\nDTSTAMP:20240115T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	req = httptest.NewRequest("PUT", "/get-cal/get-test.ics", strings.NewReader(ics))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// GET existing event
	req = httptest.NewRequest("GET", "/get-cal/get-test.ics", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("GET existing event returned %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), "VCALENDAR") {
		t.Error("GET response missing VCALENDAR")
	}

	// GET nonexistent event
	req = httptest.NewRequest("GET", "/get-cal/nonexistent.ics", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("GET nonexistent returned %d, want 404", w.Code)
	}
}

func TestDeleteEvent(t *testing.T) {
	handler, cleanup := setupTestHandler(t)
	defer cleanup()

	// Create calendar and event
	req := httptest.NewRequest("MKCALENDAR", "/del-cal", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	ics := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:del-test\r\nDTSTAMP:20240115T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	req = httptest.NewRequest("PUT", "/del-cal/del-test.ics", strings.NewReader(ics))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// DELETE
	req = httptest.NewRequest("DELETE", "/del-cal/del-test.ics", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Errorf("DELETE returned %d, want 204", w.Code)
	}

	// Verify deleted
	req = httptest.NewRequest("GET", "/del-cal/del-test.ics", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("GET after DELETE returned %d, want 404", w.Code)
	}
}

func TestReportEndpoint(t *testing.T) {
	handler, cleanup := setupTestHandler(t)
	defer cleanup()

	// Create calendar and events
	req := httptest.NewRequest("MKCALENDAR", "/report-cal", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	ics := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:report-test\r\nDTSTAMP:20240115T100000Z\r\nDTSTART:20240115T100000Z\r\nDTEND:20240115T110000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	req = httptest.NewRequest("PUT", "/report-cal/report-test.ics", strings.NewReader(ics))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// REPORT request
	reportBody := `<c:calendar-query xmlns:c="urn:ietf:params:xml:ns:caldav">
		<d:prop xmlns:d="DAV:"><d:getetag/></d:prop>
	</c:calendar-query>`
	req = httptest.NewRequest("REPORT", "/report-cal/", strings.NewReader(reportBody))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusMultiStatus {
		t.Errorf("REPORT returned %d, want 207", w.Code)
	}
}
