package ical

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ParsedEvent contains fields extracted from ICS for indexing/queries.
// The original ICS blob remains the source of truth.
type ParsedEvent struct {
	UID     string
	Summary string
	DTStart time.Time
	DTEnd   time.Time
	DTStamp time.Time
}

// Parse extracts key fields from an ICS blob.
// Returns nil if no valid VEVENT found.
func Parse(ics string) *ParsedEvent {
	// Find VEVENT block
	veventRe := regexp.MustCompile(`(?s)BEGIN:VEVENT.*?END:VEVENT`)
	match := veventRe.FindString(ics)
	if match == "" {
		return nil
	}

	e := &ParsedEvent{}

	// UID
	if m := regexp.MustCompile(`UID:(.*?)(?:\r?\n|$)`).FindStringSubmatch(match); len(m) > 1 {
		e.UID = strings.TrimSpace(m[1])
	}

	// SUMMARY
	if m := regexp.MustCompile(`SUMMARY:(.*?)(?:\r?\n|$)`).FindStringSubmatch(match); len(m) > 1 {
		e.Summary = unfold(m[1])
	}

	// DTSTART
	if m := regexp.MustCompile(`DTSTART[^:]*:(.*?)(?:\r?\n|$)`).FindStringSubmatch(match); len(m) > 1 {
		e.DTStart, _ = parseDateTime(strings.TrimSpace(m[1]))
	}

	// DTEND (fall back to DTSTART + 1 hour if missing)
	if m := regexp.MustCompile(`DTEND[^:]*:(.*?)(?:\r?\n|$)`).FindStringSubmatch(match); len(m) > 1 {
		e.DTEnd, _ = parseDateTime(strings.TrimSpace(m[1]))
	} else if !e.DTStart.IsZero() {
		e.DTEnd = e.DTStart.Add(time.Hour)
	}

	// DTSTAMP
	if m := regexp.MustCompile(`DTSTAMP[^:]*:(.*?)(?:\r?\n|$)`).FindStringSubmatch(match); len(m) > 1 {
		e.DTStamp, _ = parseDateTime(strings.TrimSpace(m[1]))
	}

	if e.UID == "" {
		return nil
	}

	return e
}

// ExtractField extracts a single field value from ICS.
func ExtractField(ics, field string) string {
	re := regexp.MustCompile(field + `[^:]*:(.*?)(?:\r?\n(?:[^ \t]|$))`)
	if m := re.FindStringSubmatch(ics); len(m) > 1 {
		return unfold(m[1])
	}
	// Try simpler pattern for single-line fields
	re = regexp.MustCompile(field + `:(.*?)(?:\r?\n|$)`)
	if m := re.FindStringSubmatch(ics); len(m) > 1 {
		return unfold(m[1])
	}
	return ""
}

// SetField replaces or adds a field in ICS.
func SetField(ics, field, value string) string {
	// Escape value for ICS
	escaped := escapeICS(value)

	// Try to replace existing field
	re := regexp.MustCompile(`(?m)^` + field + `[^:]*:.*?(?:\r?\n(?:[ \t].*?\r?\n)*)`)
	if re.MatchString(ics) {
		return re.ReplaceAllString(ics, field+":"+escaped+"\r\n")
	}

	// Add before END:VEVENT
	return strings.Replace(ics, "END:VEVENT", field+":"+escaped+"\r\nEND:VEVENT", 1)
}

// GenerateETag creates an ETag from ICS content.
func GenerateETag(ics string) string {
	// Hash based on DTSTAMP and content length
	dtstamp := ExtractField(ics, "DTSTAMP")
	return fmt.Sprintf("\"%s-%d\"", dtstamp, len(ics))
}

func parseDateTime(dt string) (time.Time, bool) {
	dt = strings.TrimSpace(dt)

	// All-day: YYYYMMDD
	if len(dt) == 8 {
		t, err := time.Parse("20060102", dt)
		return t, err == nil
	}

	// UTC: YYYYMMDDTHHmmssZ
	if strings.HasSuffix(dt, "Z") {
		t, err := time.Parse("20060102T150405Z", dt)
		return t.Local(), err == nil
	}

	// Local: YYYYMMDDTHHmmss
	if len(dt) >= 15 {
		t, err := time.Parse("20060102T150405", dt[:15])
		return t, err == nil
	}

	return time.Time{}, false
}

func unfold(s string) string {
	// Remove line folding (CRLF followed by space/tab)
	s = regexp.MustCompile(`\r?\n[ \t]`).ReplaceAllString(s, "")
	// Unescape - backslash MUST be first to avoid misinterpreting \\n as \<newline>
	s = strings.ReplaceAll(s, `\\`, "\x00") // Placeholder to avoid double-replacement
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\,`, ",")
	s = strings.ReplaceAll(s, `\;`, ";")
	s = strings.ReplaceAll(s, "\x00", "\\") // Restore backslashes
	return strings.TrimSpace(s)
}

func escapeICS(s string) string {
	s = strings.ReplaceAll(s, "\\", `\\`)
	s = strings.ReplaceAll(s, ",", `\,`)
	s = strings.ReplaceAll(s, ";", `\;`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

// FieldMap extracts all fields from a VEVENT as a map for merging.
func FieldMap(ics string) map[string]string {
	fields := make(map[string]string)

	// Find VEVENT block
	veventRe := regexp.MustCompile(`(?s)BEGIN:VEVENT\r?\n(.*?)END:VEVENT`)
	match := veventRe.FindStringSubmatch(ics)
	if len(match) < 2 {
		return fields
	}

	content := match[1]

	// Unfold continuation lines first
	content = regexp.MustCompile(`\r?\n[ \t]`).ReplaceAllString(content, "")

	// Parse each line
	lines := regexp.MustCompile(`\r?\n`).Split(content, -1)
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// Split on first colon (field name may have params like DTSTART;VALUE=DATE:)
		idx := strings.Index(line, ":")
		if idx < 0 {
			continue
		}

		// Get base field name (before any params)
		fieldPart := line[:idx]
		baseName := fieldPart
		if semi := strings.Index(fieldPart, ";"); semi >= 0 {
			baseName = fieldPart[:semi]
		}

		value := line[idx+1:]
		fields[baseName] = value

		// Also store with params for fields that need them (like DTSTART;VALUE=DATE)
		if fieldPart != baseName {
			fields[fieldPart] = value
		}
	}

	return fields
}

// BuildVEvent reconstructs a VEVENT from a field map.
func BuildVEvent(fields map[string]string) string {
	var sb strings.Builder
	sb.WriteString("BEGIN:VEVENT\r\n")

	// Write fields in a reasonable order
	order := []string{"UID", "DTSTAMP", "DTSTART", "DTEND", "SUMMARY", "DESCRIPTION", "LOCATION", "URL", "RRULE", "CATEGORIES", "STATUS"}

	written := make(map[string]bool)
	for _, field := range order {
		if v, ok := fields[field]; ok {
			sb.WriteString(field + ":" + v + "\r\n")
			written[field] = true
		}
	}

	// Write remaining fields
	for k, v := range fields {
		// Skip if already written or if it's a parameterized version of a base field
		if written[k] {
			continue
		}
		if semi := strings.Index(k, ";"); semi >= 0 {
			base := k[:semi]
			if written[base] {
				continue
			}
		}
		sb.WriteString(k + ":" + v + "\r\n")
	}

	sb.WriteString("END:VEVENT\r\n")
	return sb.String()
}

// WrapVCalendar wraps a VEVENT in a VCALENDAR.
func WrapVCalendar(vevent string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//caldav-mirror//EN\r\n" + vevent + "END:VCALENDAR\r\n"
}
