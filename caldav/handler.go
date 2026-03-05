package caldav

import (
	"encoding/xml"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/petegriffiths/caldav-mirror/ical"
	"github.com/petegriffiths/caldav-mirror/storage"
	"github.com/petegriffiths/caldav-mirror/sync"
)

const (
	maxRequestBodySize = 1 << 20 // 1 MB - reasonable for ICS files
)

// Handler implements CalDAV protocol endpoints.
type Handler struct {
	store  *storage.Store
	syncer *sync.Syncer
}

// NewHandler creates a new CalDAV handler.
func NewHandler(store *storage.Store, syncer *sync.Syncer) *Handler {
	return &Handler{store: store, syncer: syncer}
}

// ServeHTTP routes CalDAV methods.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	log.Printf("%s %s", r.Method, r.URL.Path)

	switch r.Method {
	case "OPTIONS":
		h.handleOptions(w, r)
	case "PROPFIND":
		h.handlePropfind(w, r)
	case "REPORT":
		h.handleReport(w, r)
	case "PUT":
		h.handlePut(w, r)
	case "GET":
		h.handleGet(w, r)
	case "DELETE":
		h.handleDelete(w, r)
	case "MKCALENDAR":
		h.handleMkcalendar(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) handleOptions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "OPTIONS, GET, PUT, DELETE, PROPFIND, REPORT, MKCALENDAR")
	w.Header().Set("DAV", "1, 2, calendar-access")
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) handlePropfind(w http.ResponseWriter, r *http.Request) {
	depth := r.Header.Get("Depth")
	if depth == "" {
		depth = "1"
	}

	body, _ := readLimitedBody(r)
	path := strings.TrimSuffix(r.URL.Path, "/")

	// Root - list calendars
	if path == "" || path == "/" {
		h.propfindRoot(w, depth)
		return
	}

	// Calendar collection
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 1 {
		if !validatePathSegment(parts[0]) {
			http.Error(w, "Invalid path", http.StatusBadRequest)
			return
		}
		h.propfindCalendar(w, parts[0], depth)
		return
	}

	// Event
	if len(parts) == 2 {
		if !validatePathSegment(parts[0]) || !validatePathSegment(strings.TrimSuffix(parts[1], ".ics")) {
			http.Error(w, "Invalid path", http.StatusBadRequest)
			return
		}
		h.propfindEvent(w, parts[0], parts[1])
		return
	}

	http.Error(w, "Not found", http.StatusNotFound)
	_ = body // TODO: parse requested props
}

func (h *Handler) propfindRoot(w http.ResponseWriter, depth string) {
	calendars, err := h.store.ListCalendars()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var responses []response
	// Root response
	responses = append(responses, response{
		Href: "/",
		Propstat: propstat{
			Prop: prop{
				ResourceType: resourceType{Collection: &struct{}{}, CalendarHomeSet: &struct{}{}},
				DisplayName:  "Calendars",
			},
			Status: "HTTP/1.1 200 OK",
		},
	})

	if depth != "0" {
		for _, cal := range calendars {
			responses = append(responses, response{
				Href: "/" + cal.ID + "/",
				Propstat: propstat{
					Prop: prop{
						ResourceType: resourceType{Collection: &struct{}{}, Calendar: &struct{}{}},
						DisplayName:  cal.DisplayName,
						CTag:         cal.CTag,
					},
					Status: "HTTP/1.1 200 OK",
				},
			})
		}
	}

	h.writeMultistatus(w, responses)
}

func (h *Handler) propfindCalendar(w http.ResponseWriter, calID, depth string) {
	cal, err := h.store.GetCalendar(calID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if cal == nil {
		http.Error(w, "Calendar not found", http.StatusNotFound)
		return
	}

	var responses []response
	responses = append(responses, response{
		Href: "/" + cal.ID + "/",
		Propstat: propstat{
			Prop: prop{
				ResourceType: resourceType{Collection: &struct{}{}, Calendar: &struct{}{}},
				DisplayName:  cal.DisplayName,
				CTag:         cal.CTag,
			},
			Status: "HTTP/1.1 200 OK",
		},
	})

	if depth != "0" {
		events, err := h.store.GetEventsByCalendar(calID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for _, evt := range events {
			responses = append(responses, response{
				Href: "/" + calID + "/" + evt.UID + ".ics",
				Propstat: propstat{
					Prop: prop{
						GetETag:     evt.ETag,
						GetCType:    "text/calendar; component=vevent",
						DisplayName: evt.Summary,
					},
					Status: "HTTP/1.1 200 OK",
				},
			})
		}
	}

	h.writeMultistatus(w, responses)
}

func (h *Handler) propfindEvent(w http.ResponseWriter, calID, uid string) {
	uid = strings.TrimSuffix(uid, ".ics")
	evt, err := h.store.GetEvent(uid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if evt == nil {
		http.Error(w, "Event not found", http.StatusNotFound)
		return
	}

	h.writeMultistatus(w, []response{{
		Href: "/" + calID + "/" + uid + ".ics",
		Propstat: propstat{
			Prop: prop{
				GetETag:     evt.ETag,
				GetCType:    "text/calendar; component=vevent",
				DisplayName: evt.Summary,
			},
			Status: "HTTP/1.1 200 OK",
		},
	}})
}

func (h *Handler) handleReport(w http.ResponseWriter, r *http.Request) {
	body, err := readLimitedBody(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "Calendar ID required", http.StatusBadRequest)
		return
	}
	calID := parts[0]

	if !validatePathSegment(calID) {
		http.Error(w, "Invalid calendar ID", http.StatusBadRequest)
		return
	}

	// Parse time-range filter
	start, end := parseTimeRange(string(body))

	var events []storage.Event
	if !start.IsZero() && !end.IsZero() {
		events, err = h.store.GetEventsInRange(calID, start, end)
	} else {
		events, err = h.store.GetEventsByCalendar(calID)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Check if calendar-data was requested
	wantData := strings.Contains(string(body), "calendar-data")

	var responses []response
	for _, evt := range events {
		resp := response{
			Href: "/" + calID + "/" + evt.UID + ".ics",
			Propstat: propstat{
				Prop: prop{
					GetETag: evt.ETag,
				},
				Status: "HTTP/1.1 200 OK",
			},
		}
		if wantData {
			resp.Propstat.Prop.CalendarData = evt.ICSBlob
		}
		responses = append(responses, resp)
	}

	h.writeMultistatus(w, responses)
}

func (h *Handler) handlePut(w http.ResponseWriter, r *http.Request) {
	body, err := readLimitedBody(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	icsBlob := string(body)

	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	calID := parts[0]
	uid := strings.TrimSuffix(parts[1], ".ics")

	// Validate path segments to prevent traversal attacks
	if !validatePathSegment(calID) || !validatePathSegment(uid) {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}

	// Ensure calendar exists
	cal, err := h.store.GetCalendar(calID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if cal == nil {
		http.Error(w, "Calendar not found", http.StatusNotFound)
		return
	}

	// Parse ICS
	parsed := ical.Parse(icsBlob)
	if parsed == nil {
		http.Error(w, "Invalid ICS", http.StatusBadRequest)
		return
	}

	// Use UID from path, or from ICS if not in path
	if uid == "" {
		uid = parsed.UID
	}

	// Check If-Match for conditional update
	ifMatch := r.Header.Get("If-Match")
	if ifMatch != "" {
		existing, _ := h.store.GetEvent(uid)
		if existing != nil && existing.ETag != "" && existing.ETag != ifMatch {
			http.Error(w, "Precondition Failed", http.StatusPreconditionFailed)
			return
		}
	}

	// Check If-None-Match for conditional create
	ifNoneMatch := r.Header.Get("If-None-Match")
	if ifNoneMatch == "*" {
		existing, _ := h.store.GetEvent(uid)
		if existing != nil {
			http.Error(w, "Precondition Failed", http.StatusPreconditionFailed)
			return
		}
	}

	etag := ical.GenerateETag(icsBlob)

	evt := &storage.Event{
		UID:        uid,
		CalendarID: calID,
		ICSBlob:    icsBlob,
		ETag:       etag,
		Summary:    parsed.Summary,
		DTStart:    parsed.DTStart,
		DTEnd:      parsed.DTEnd,
		DTStamp:    parsed.DTStamp,
	}

	if err := h.store.PutEvent(evt); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Trigger immediate sync if syncer available
	if h.syncer != nil {
		go h.syncer.SyncNow()
	}

	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusCreated)
}

func (h *Handler) handleGet(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}

	calID := parts[0]
	uid := strings.TrimSuffix(parts[1], ".ics")

	if !validatePathSegment(calID) || !validatePathSegment(uid) {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}

	evt, err := h.store.GetEvent(uid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if evt == nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("ETag", evt.ETag)
	w.Write([]byte(evt.ICSBlob))
}

func (h *Handler) handleDelete(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}

	calID := parts[0]
	uid := strings.TrimSuffix(parts[1], ".ics")

	if !validatePathSegment(calID) || !validatePathSegment(uid) {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}

	if err := h.store.DeleteEvent(uid); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Trigger immediate sync if syncer available
	if h.syncer != nil {
		go h.syncer.SyncNow()
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleMkcalendar(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	if path == "" || !validatePathSegment(path) {
		http.Error(w, "Invalid calendar ID", http.StatusBadRequest)
		return
	}

	// Parse optional display name from body
	body, _ := readLimitedBody(r)
	displayName := path
	if len(body) > 0 {
		// Try to extract displayname from XML
		if m := regexp.MustCompile(`<[^>]*displayname[^>]*>([^<]+)<`).FindSubmatch(body); len(m) > 1 {
			displayName = string(m[1])
		}
	}

	// X-Upstream-Path header allows mapping local ID to different upstream path
	upstreamPath := r.Header.Get("X-Upstream-Path")

	// Check if exists
	existing, _ := h.store.GetCalendar(path)
	if existing != nil {
		http.Error(w, "Calendar already exists", http.StatusMethodNotAllowed)
		return
	}

	if err := h.store.CreateCalendarWithUpstream(path, displayName, upstreamPath); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
}

// XML types for multistatus responses

type multistatus struct {
	XMLName   xml.Name   `xml:"DAV: multistatus"`
	Responses []response `xml:"response"`
}

type response struct {
	Href     string   `xml:"href"`
	Propstat propstat `xml:"propstat"`
}

type propstat struct {
	Prop   prop   `xml:"prop"`
	Status string `xml:"status"`
}

type prop struct {
	ResourceType resourceType `xml:"resourcetype,omitempty"`
	DisplayName  string       `xml:"displayname,omitempty"`
	CTag         string       `xml:"http://calendarserver.org/ns/ getctag,omitempty"`
	GetETag      string       `xml:"getetag,omitempty"`
	GetCType     string       `xml:"getcontenttype,omitempty"`
	CalendarData string       `xml:"urn:ietf:params:xml:ns:caldav calendar-data,omitempty"`
}

type resourceType struct {
	Collection      *struct{} `xml:"collection,omitempty"`
	Calendar        *struct{} `xml:"urn:ietf:params:xml:ns:caldav calendar,omitempty"`
	CalendarHomeSet *struct{} `xml:"urn:ietf:params:xml:ns:caldav calendar-home-set,omitempty"`
}

func (h *Handler) writeMultistatus(w http.ResponseWriter, responses []response) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)

	ms := multistatus{Responses: responses}
	w.Write([]byte(xml.Header))
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	enc.Encode(ms)
}

func parseTimeRange(body string) (start, end time.Time) {
	// Parse CalDAV time-range filter
	// <c:time-range start="20060102T150405Z" end="20060102T150405Z"/>
	re := regexp.MustCompile(`time-range[^>]*start="([^"]+)"[^>]*end="([^"]+)"`)
	m := re.FindStringSubmatch(body)
	if len(m) < 3 {
		return
	}

	start, _ = time.Parse("20060102T150405Z", m[1])
	end, _ = time.Parse("20060102T150405Z", m[2])
	return
}

// readLimitedBody reads a request body with size limit.
func readLimitedBody(r *http.Request) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize))
}

// validatePathSegment returns true if segment is safe (no path traversal).
func validatePathSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	if strings.ContainsAny(s, "/\\") {
		return false
	}
	return true
}
