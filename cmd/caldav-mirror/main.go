package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/petegriffiths/caldav-mirror/internal/caldav"
	"github.com/petegriffiths/caldav-mirror/internal/storage"
	"github.com/petegriffiths/caldav-mirror/internal/sync"
)

func main() {
	var (
		listenAddr   = flag.String("listen", "127.0.0.1:8080", "Address to listen on")
		dbPath       = flag.String("db", "caldav-mirror.db", "Path to SQLite database")
		upstreamURL  = flag.String("upstream", "", "Upstream CalDAV server URL (e.g., https://caldav.icloud.com)")
		upstreamUser = flag.String("user", "", "Upstream username")
		upstreamPass = flag.String("pass", "", "Upstream password (or use CALDAV_UPSTREAM_PASS env)")
		ensureCal    = flag.String("ensure-calendar", "", "Ensure calendar exists: local-id:upstream-path (e.g., ping:ping-tasks)")
	)
	flag.Parse()

	// Allow password from environment
	if *upstreamPass == "" {
		*upstreamPass = os.Getenv("CALDAV_UPSTREAM_PASS")
	}

	// Initialize storage
	store, err := storage.New(*dbPath)
	if err != nil {
		log.Fatalf("Failed to initialize storage: %v", err)
	}
	defer store.Close()

	// Ensure calendar exists if specified
	if *ensureCal != "" {
		parts := strings.SplitN(*ensureCal, ":", 2)
		localID := parts[0]
		upstreamPath := ""
		if len(parts) > 1 {
			upstreamPath = parts[1]
		}
		if cal, _ := store.GetCalendar(localID); cal == nil {
			if err := store.CreateCalendarWithUpstream(localID, localID, upstreamPath); err != nil {
				log.Printf("Warning: failed to create calendar %s: %v", localID, err)
			} else {
				log.Printf("Created calendar: %s -> %s", localID, upstreamPath)
			}
		}
	}

	// Initialize upstream syncer (optional - can run without upstream)
	var syncer *sync.Syncer
	if *upstreamURL != "" && *upstreamUser != "" && *upstreamPass != "" {
		syncer = sync.New(store, *upstreamURL, *upstreamUser, *upstreamPass)
		go syncer.Start()
		defer syncer.Stop()
		log.Printf("Upstream sync enabled: %s", *upstreamURL)
	} else {
		log.Println("Running in local-only mode (no upstream configured)")
	}

	// Initialize CalDAV handler
	handler := caldav.NewHandler(store, syncer)

	// Start server
	server := &http.Server{
		Addr:    *listenAddr,
		Handler: handler,
	}

	// Graceful shutdown
	done := make(chan struct{})
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		log.Println("Shutting down...")
		server.Close()
		close(done)
	}()

	log.Printf("caldav-mirror listening on %s", *listenAddr)
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatalf("Server error: %v", err)
	}

	<-done
}
