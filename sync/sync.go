package sync

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/petegriffiths/caldav-mirror/ical"
	"github.com/petegriffiths/caldav-mirror/storage"
)

// Syncer handles bidirectional sync with upstream CalDAV.
type Syncer struct {
	store        *storage.Store
	upstreamURL  string
	upstreamUser string
	upstreamPass string
	client       *http.Client
	syncCh       chan struct{}
	stopCh       chan struct{}
	drainMu      sync.Mutex // Prevents concurrent drainOutbox calls
}

// New creates a new Syncer.
func New(store *storage.Store, upstreamURL, user, pass string) *Syncer {
	return &Syncer{
		store:        store,
		upstreamURL:  strings.TrimSuffix(upstreamURL, "/"),
		upstreamUser: user,
		upstreamPass: pass,
		client:       &http.Client{Timeout: 30 * time.Second},
		syncCh:       make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
	}
}

// Start begins the background sync loop.
func (s *Syncer) Start() {
	log.Println("Syncer started")

	// Initial sync
	s.drainOutbox()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.syncCh:
			s.drainOutbox()
		case <-ticker.C:
			s.drainOutbox()
		case <-s.stopCh:
			log.Println("Syncer stopped")
			return
		}
	}
}

// Stop halts the sync loop.
func (s *Syncer) Stop() {
	close(s.stopCh)
}

// SyncNow triggers an immediate sync attempt.
func (s *Syncer) SyncNow() {
	select {
	case s.syncCh <- struct{}{}:
	default:
		// Channel full, sync already pending
	}
}

// drainOutbox processes pending operations.
func (s *Syncer) drainOutbox() {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()

	entries, err := s.store.GetPendingOutbox(50)
	if err != nil {
		log.Printf("Failed to get outbox: %v", err)
		return
	}

	if len(entries) == 0 {
		return
	}

	log.Printf("Processing %d outbox entries", len(entries))

	for _, entry := range entries {
		var syncErr error

		switch entry.Operation {
		case "PUT":
			syncErr = s.pushEvent(entry.CalendarID, entry.UID, entry.ICSBlob)
		case "DELETE":
			syncErr = s.deleteEvent(entry.CalendarID, entry.UID)
		}

		if syncErr != nil {
			log.Printf("Sync failed for %s/%s (%s): %v", entry.CalendarID, entry.UID, entry.Operation, syncErr)
			s.store.MarkOutboxAttempt(entry.ID, syncErr.Error())

			// If it's a 4xx error (client error), probably won't succeed on retry
			if strings.Contains(syncErr.Error(), "404") || strings.Contains(syncErr.Error(), "403") {
				log.Printf("Removing failed entry (client error): %s/%s", entry.CalendarID, entry.UID)
				s.store.RemoveOutboxEntry(entry.ID)
			}
		} else {
			log.Printf("Synced: %s/%s (%s)", entry.CalendarID, entry.UID, entry.Operation)
			s.store.RemoveOutboxEntry(entry.ID)
		}
	}
}

func (s *Syncer) pushEvent(calendarID, uid, icsBlob string) error {
	upstreamPath, err := s.store.GetUpstreamPath(calendarID)
	if err != nil {
		return fmt.Errorf("get upstream path: %w", err)
	}
	url := fmt.Sprintf("%s/%s/%s.ics", s.upstreamURL, upstreamPath, uid)

	req, err := http.NewRequest("PUT", url, strings.NewReader(icsBlob))
	if err != nil {
		return err
	}

	req.SetBasicAuth(s.upstreamUser, s.upstreamPass)
	req.Header.Set("Content-Type", "text/calendar; charset=utf-8")

	// Get current ETag for conditional update
	evt, _ := s.store.GetEvent(uid)
	if evt != nil && evt.ETag != "" {
		req.Header.Set("If-Match", evt.ETag)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusPreconditionFailed {
		// ETag mismatch - need to merge
		return s.handleConflict(calendarID, uid, icsBlob)
	}

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("PUT failed: %s - %s", resp.Status, string(body))
	}

	// Update local ETag from response
	if etag := resp.Header.Get("ETag"); etag != "" {
		s.store.MarkEventSynced(uid, etag)
	}

	return nil
}

func (s *Syncer) deleteEvent(calendarID, uid string) error {
	upstreamPath, err := s.store.GetUpstreamPath(calendarID)
	if err != nil {
		return fmt.Errorf("get upstream path: %w", err)
	}
	url := fmt.Sprintf("%s/%s/%s.ics", s.upstreamURL, upstreamPath, uid)

	req, err := http.NewRequest("DELETE", url, nil)
	if err != nil {
		return err
	}

	req.SetBasicAuth(s.upstreamUser, s.upstreamPass)

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// 404 is fine - already deleted
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("DELETE failed: %s - %s", resp.Status, string(body))
	}

	return nil
}

func (s *Syncer) handleConflict(calendarID, uid, localICS string) error {
	upstreamPath, err := s.store.GetUpstreamPath(calendarID)
	if err != nil {
		return fmt.Errorf("get upstream path: %w", err)
	}
	// Fetch remote version
	url := fmt.Sprintf("%s/%s/%s.ics", s.upstreamURL, upstreamPath, uid)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err
	}

	req.SetBasicAuth(s.upstreamUser, s.upstreamPass)

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		// Remote deleted, push our version without If-Match
		return s.forcePush(calendarID, uid, localICS)
	}

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("GET for merge failed: %s - %s", resp.Status, string(body))
	}

	remoteBody, _ := io.ReadAll(resp.Body)
	remoteICS := string(remoteBody)
	remoteETag := resp.Header.Get("ETag")

	// Merge and push
	merged := mergeEvents(localICS, remoteICS)

	return s.pushWithETag(calendarID, uid, merged, remoteETag)
}

func (s *Syncer) forcePush(calendarID, uid, icsBlob string) error {
	upstreamPath, err := s.store.GetUpstreamPath(calendarID)
	if err != nil {
		return fmt.Errorf("get upstream path: %w", err)
	}
	url := fmt.Sprintf("%s/%s/%s.ics", s.upstreamURL, upstreamPath, uid)

	req, err := http.NewRequest("PUT", url, strings.NewReader(icsBlob))
	if err != nil {
		return err
	}

	req.SetBasicAuth(s.upstreamUser, s.upstreamPass)
	req.Header.Set("Content-Type", "text/calendar; charset=utf-8")
	// No If-Match - force overwrite

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("force PUT failed: %s - %s", resp.Status, string(body))
	}

	if etag := resp.Header.Get("ETag"); etag != "" {
		s.store.MarkEventSynced(uid, etag)
	}

	return nil
}

func (s *Syncer) pushWithETag(calendarID, uid, icsBlob, etag string) error {
	upstreamPath, err := s.store.GetUpstreamPath(calendarID)
	if err != nil {
		return fmt.Errorf("get upstream path: %w", err)
	}
	url := fmt.Sprintf("%s/%s/%s.ics", s.upstreamURL, upstreamPath, uid)

	req, err := http.NewRequest("PUT", url, strings.NewReader(icsBlob))
	if err != nil {
		return err
	}

	req.SetBasicAuth(s.upstreamUser, s.upstreamPass)
	req.Header.Set("Content-Type", "text/calendar; charset=utf-8")
	if etag != "" {
		req.Header.Set("If-Match", etag)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("PUT with ETag failed: %s - %s", resp.Status, string(body))
	}

	if newEtag := resp.Header.Get("ETag"); newEtag != "" {
		s.store.MarkEventSynced(uid, newEtag)
	}

	return nil
}

// mergeEvents performs field-level merge between local and remote ICS.
// For fields changed on one side only, takes that change.
// For fields changed on both, uses DTSTAMP to determine newer.
func mergeEvents(localICS, remoteICS string) string {
	localFields := ical.FieldMap(localICS)
	remoteFields := ical.FieldMap(remoteICS)

	// We need a baseline to detect changes, but we don't have it stored.
	// For now, we treat this as: prefer remote for unchanged local, prefer local for changed local.
	// Without baseline, we approximate: take non-empty over empty, prefer remote for equal.

	// Parse timestamps for fallback
	localParsed := ical.Parse(localICS)
	remoteParsed := ical.Parse(remoteICS)

	localNewer := false
	if localParsed != nil && remoteParsed != nil {
		localNewer = localParsed.DTStamp.After(remoteParsed.DTStamp)
	}

	merged := make(map[string]string)

	// Collect all field names
	allFields := make(map[string]bool)
	for k := range localFields {
		allFields[k] = true
	}
	for k := range remoteFields {
		allFields[k] = true
	}

	for field := range allFields {
		localVal := localFields[field]
		remoteVal := remoteFields[field]

		switch {
		case localVal == "" && remoteVal != "":
			// Remote has it, local doesn't - take remote (field added remotely)
			merged[field] = remoteVal
		case localVal != "" && remoteVal == "":
			// Local has it, remote doesn't - take local (field added locally)
			merged[field] = localVal
		case localVal == remoteVal:
			// Same - take either
			merged[field] = localVal
		default:
			// Both different - use timestamp
			if localNewer {
				merged[field] = localVal
			} else {
				merged[field] = remoteVal
			}
		}
	}

	// Update DTSTAMP to now (we're creating a new version)
	merged["DTSTAMP"] = time.Now().UTC().Format("20060102T150405Z")

	// Rebuild ICS
	vevent := ical.BuildVEvent(merged)
	return ical.WrapVCalendar(vevent)
}
