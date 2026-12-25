package main

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/chat"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/settings"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/twitch"
)

//go:embed web
var pages embed.FS

const (
	address             = "127.0.0.1:8787"
	defaultPingInterval = 15 * time.Second
)

func eventFrame(event events.Event) string {
	topic := ""
	if event.Topic != "chat" {
		topic = "event: " + event.Topic + "\n"
	}
	data := strings.ReplaceAll(strings.ReplaceAll(event.Data, "\r\n", "\n"), "\r", "\n")
	return topic + "data: " + strings.ReplaceAll(data, "\n", "\ndata: ") + "\n\n"
}

func handler(ctx context.Context, db *sql.DB) http.Handler {
	return newHandler(ctx, db, defaultPingInterval)
}

func newHandler(ctx context.Context, db *sql.DB, pingInterval time.Duration) http.Handler {
	files, err := fs.Sub(pages, "web")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	bus := new(events.Bus)
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		messages, unsubscribe := bus.Subscribe()
		defer unsubscribe()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		controller := http.NewResponseController(w)
		if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
			return
		}
		if err := controller.Flush(); err != nil {
			return
		}
		var ping <-chan time.Time
		if pingInterval > 0 {
			ticker := time.NewTicker(pingInterval)
			defer ticker.Stop()
			ping = ticker.C
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ping:
				if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
					return
				}
				if err := controller.Flush(); err != nil {
					return
				}
			case event, ok := <-messages:
				if !ok {
					return
				}
				if _, err := fmt.Fprint(w, eventFrame(event)); err != nil {
					return
				}
				if err := controller.Flush(); err != nil {
					return
				}
			}
		}
	})
	tw := twitch.Register(ctx, mux, db, address)
	settings.Register(mux, db, bus)
	chat.Register(mux, bus)
	chat.RegisterLive(ctx, mux, bus, tw)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readOnly := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		callback := r.Host == "localhost:8787" && r.URL.Path == twitch.Callback && r.Method == http.MethodGet
		if (r.Host != address && !callback) || (!readOnly && r.Header.Get("Origin") != "http://"+address) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		mux.ServeHTTP(w, r)
	})
}

func databasePath(dir string) string {
	current := filepath.Join(dir, "Open Stream Dashboard", "open-stream-dashboard.db")
	if _, err := os.Stat(current); os.IsNotExist(err) {
		// Keep existing profiles in place to avoid copying SQLite files or credentials.
		legacy := filepath.Join(dir, "StreamKit", "streamkit.db")
		if _, err := os.Stat(legacy); !os.IsNotExist(err) {
			return legacy
		}
	}
	return current
}

func run() error {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	db, err := storage.Open(databasePath(configDir))
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := http.Server{Addr: address, Handler: handler(ctx, db), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("Панель: http://%s/", address)
	return server.ListenAndServe()
}

func main() {
	log.Fatal(run())
}
