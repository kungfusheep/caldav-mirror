package ical

import (
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		ics     string
		wantUID string
		wantSum string
		wantNil bool
	}{
		{
			name: "basic event",
			ics: `BEGIN:VCALENDAR
BEGIN:VEVENT
UID:test-123
SUMMARY:Test Event
DTSTART:20240115T100000Z
DTEND:20240115T110000Z
DTSTAMP:20240115T090000Z
END:VEVENT
END:VCALENDAR`,
			wantUID: "test-123",
			wantSum: "Test Event",
		},
		{
			name: "event with CRLF",
			ics: "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:crlf-test\r\nSUMMARY:CRLF Test\r\nDTSTART:20240115T100000Z\r\nDTSTAMP:20240115T090000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
			wantUID: "crlf-test",
			wantSum: "CRLF Test",
		},
		{
			name:    "no vevent",
			ics:     "BEGIN:VCALENDAR\nEND:VCALENDAR",
			wantNil: true,
		},
		{
			name: "no uid",
			ics: `BEGIN:VCALENDAR
BEGIN:VEVENT
SUMMARY:No UID
DTSTART:20240115T100000Z
END:VEVENT
END:VCALENDAR`,
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Parse(tt.ics)
			if tt.wantNil {
				if got != nil {
					t.Errorf("Parse() = %v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("Parse() = nil, want non-nil")
			}
			if got.UID != tt.wantUID {
				t.Errorf("UID = %q, want %q", got.UID, tt.wantUID)
			}
			if got.Summary != tt.wantSum {
				t.Errorf("Summary = %q, want %q", got.Summary, tt.wantSum)
			}
		})
	}
}

func TestUnfoldEscapeRoundtrip(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"simple", "Hello World"},
		{"newline", "Line1\nLine2"},
		{"comma", "One, Two, Three"},
		{"semicolon", "A; B; C"},
		{"backslash", `Path\to\file`},
		{"all special", `Test\n,;\stuff`},
		{"backslash-n literal", `\\n should stay as backslash-n`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			escaped := escapeICS(tt.input)
			unescaped := unfold(escaped)
			if unescaped != tt.input {
				t.Errorf("roundtrip failed:\n  input:     %q\n  escaped:   %q\n  unescaped: %q", tt.input, escaped, unescaped)
			}
		})
	}
}

func TestUnfoldBackslashOrder(t *testing.T) {
	// This is the critical escape order bug test
	// \\n in ICS should become \n (backslash + n), not a newline

	// escapeICS("a\nb") should produce "a\\nb" (escaped newline)
	escaped := escapeICS("a\nb")
	if escaped != `a\nb` {
		t.Errorf("escapeICS newline = %q, want %q", escaped, `a\nb`)
	}

	// escapeICS(`a\nb`) should produce `a\\nb` (escaped backslash, then literal n, then b)
	escapedLiteral := escapeICS(`a\nb`)
	if escapedLiteral != `a\\nb` {
		t.Errorf("escapeICS literal backslash-n = %q, want %q", escapedLiteral, `a\\nb`)
	}

	// unfold(`a\\nb`) should produce `a\nb` (literal backslash-n-b)
	unescaped := unfold(`a\\nb`)
	if unescaped != `a\nb` {
		t.Errorf("unfold backslash-n = %q, want %q", unescaped, `a\nb`)
	}

	// unfold(`a\nb`) should produce "a\nb" (actual newline)
	unescapedNL := unfold(`a\nb`)
	if unescapedNL != "a\nb" {
		t.Errorf("unfold escaped newline = %q, want %q", unescapedNL, "a\nb")
	}
}

func TestFieldMap(t *testing.T) {
	ics := `BEGIN:VCALENDAR
BEGIN:VEVENT
UID:field-map-test
SUMMARY:Test Summary
DTSTART;VALUE=DATE:20240115
DESCRIPTION:Line 1
 continued on line 2
END:VEVENT
END:VCALENDAR`

	fields := FieldMap(ics)

	if fields["UID"] != "field-map-test" {
		t.Errorf("UID = %q, want %q", fields["UID"], "field-map-test")
	}
	if fields["SUMMARY"] != "Test Summary" {
		t.Errorf("SUMMARY = %q, want %q", fields["SUMMARY"], "Test Summary")
	}
	// DTSTART with params should have base name stored
	if fields["DTSTART"] == "" && fields["DTSTART;VALUE=DATE"] == "" {
		t.Error("DTSTART not found in fields")
	}
}

func TestBuildVEvent(t *testing.T) {
	fields := map[string]string{
		"UID":     "build-test",
		"SUMMARY": "Built Event",
		"DTSTAMP": "20240115T100000Z",
	}

	vevent := BuildVEvent(fields)

	if !contains(vevent, "UID:build-test") {
		t.Error("missing UID in built event")
	}
	if !contains(vevent, "SUMMARY:Built Event") {
		t.Error("missing SUMMARY in built event")
	}
	if !contains(vevent, "BEGIN:VEVENT") || !contains(vevent, "END:VEVENT") {
		t.Error("missing VEVENT wrapper")
	}
}

func TestWrapVCalendar(t *testing.T) {
	vevent := "BEGIN:VEVENT\r\nUID:test\r\nEND:VEVENT\r\n"
	vcal := WrapVCalendar(vevent)

	if !contains(vcal, "BEGIN:VCALENDAR") {
		t.Error("missing VCALENDAR start")
	}
	if !contains(vcal, "END:VCALENDAR") {
		t.Error("missing VCALENDAR end")
	}
	if !contains(vcal, "VERSION:2.0") {
		t.Error("missing VERSION")
	}
	if !contains(vcal, vevent) {
		t.Error("VEVENT not included")
	}
}

func TestParseDateTime(t *testing.T) {
	tests := []struct {
		input   string
		wantOK  bool
		wantStr string // RFC3339 for comparison
	}{
		{"20240115", true, "2024-01-15"},
		{"20240115T100000Z", true, "2024-01-15"},
		{"20240115T100000", true, "2024-01-15"},
		{"invalid", false, ""},
		{"", false, ""},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, ok := parseDateTime(tt.input)
			if ok != tt.wantOK {
				t.Errorf("parseDateTime(%q) ok = %v, want %v", tt.input, ok, tt.wantOK)
				return
			}
			if ok && !contains(got.Format(time.RFC3339), tt.wantStr) {
				t.Errorf("parseDateTime(%q) = %v, want date containing %q", tt.input, got, tt.wantStr)
			}
		})
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 || findSubstring(s, substr))
}

func findSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
