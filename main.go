package main

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/achievements"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/alerts"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/backup"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/bot"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/chat"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/counters"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/credits"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/donatestats"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/donations"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/emotes"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/goal"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/media"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/obs"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/overlays"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/polls"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/settings"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/themes"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/tray"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/tts"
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

func dbDataDir(db *sql.DB) string {
	if db != nil {
		rows, err := db.Query(`PRAGMA database_list`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var (
					seq  int
					name string
					file string
				)
				if err := rows.Scan(&seq, &name, &file); err == nil && name == "main" && file != "" {
					return filepath.Dir(file)
				}
			}
		}
	}
	return filepath.Join(os.TempDir(), "osd-data")
}

func themesDirForDB(db *sql.DB) string {
	return filepath.Join(dbDataDir(db), "themes", "chat")
}

func goalThemesDirForDB(db *sql.DB) string {
	return filepath.Join(dbDataDir(db), "themes", "goal")
}

func counterThemesDirForDB(db *sql.DB) string {
	return filepath.Join(dbDataDir(db), "themes", "counters")
}

func pollThemesDirForDB(db *sql.DB) string {
	return filepath.Join(dbDataDir(db), "themes", "polls")
}

func emotesCachePathForDB(db *sql.DB) string {
	return filepath.Join(dbDataDir(db), "cache", "emotes.json")
}

func newHandler(ctx context.Context, db *sql.DB, pingInterval time.Duration) http.Handler {
	files, err := fs.Sub(pages, "web")
	if err != nil {
		panic(err)
	}
	overlayHTML, err := fs.ReadFile(files, "chat.html")
	if err != nil {
		panic(err)
	}
	ttsHTML, err := fs.ReadFile(files, "tts.html")
	if err != nil {
		panic(err)
	}
	alertsHTML, err := fs.ReadFile(files, "alerts.html")
	if err != nil {
		panic(err)
	}
	goalHTML, err := fs.ReadFile(files, "goal.html")
	if err != nil {
		panic(err)
	}
	donateStatsHTML, err := fs.ReadFile(files, "donate-stats.html")
	if err != nil {
		panic(err)
	}
	counterHTML, err := fs.ReadFile(files, "counter.html")
	if err != nil {
		panic(err)
	}
	dockCountersHTML, err := fs.ReadFile(files, "dock-counters.html")
	if err != nil {
		panic(err)
	}
	endStreamHTML, err := fs.ReadFile(files, "end-stream.html")
	if err != nil {
		panic(err)
	}
	raidHTML, err := fs.ReadFile(files, "raid.html")
	if err != nil {
		panic(err)
	}
	creditsHTML, err := fs.ReadFile(files, "credits.html")
	if err != nil {
		panic(err)
	}
	pollsHTML, err := fs.ReadFile(files, "polls.html")
	if err != nil {
		panic(err)
	}
	mediaHTML, err := fs.ReadFile(files, "media.html")
	if err != nil {
		panic(err)
	}
	dockMediaHTML, err := fs.ReadFile(files, "dock-media.html")
	if err != nil {
		panic(err)
	}
	achievementsHTML, err := fs.ReadFile(files, "achievements.html")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	bus := new(events.Bus)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/x-icon")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(faviconICO)
	})
	mux.HandleFunc("GET /app/info", newAppInfoHandler(nil))
	tray.RegisterRoutes(mux)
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
	themeStore := themes.NewStore(themesDirForDB(db))
	chatSvc := chat.Register(ctx, mux, db, bus, chat.Options{
		OverlayHTML: overlayHTML,
		ThemeExists: themeStore.Exists,
	})
	chat.RegisterLive(ctx, mux, bus, tw, chatSvc)
	emoteMgr := emotes.Register(ctx, mux, bus, tw, emotes.Options{
		CachePath: emotesCachePathForDB(db),
	})
	botSvc := bot.Register(ctx, mux, db, bus, tw, bot.Options{})
	ttsSvc := tts.Register(ctx, mux, db, bus, tw, botSvc, emoteMgr, tts.Options{
		DataDir:                   dbDataDir(db),
		OverlayHTML:               ttsHTML,
		DisableRedemptionEventSub: true,
	})
	donations.Register(ctx, mux, db, bus, tw, donations.Options{})
	alerts.Register(ctx, mux, db, bus, ttsSvc, alerts.Options{
		DataDir:     dbDataDir(db),
		OverlayHTML: alertsHTML,
	})
	goalThemeStore := themes.NewStoreWithBuiltIns(goalThemesDirForDB(db), goal.BuiltInThemes())
	goalSvc := goal.Register(ctx, mux, db, bus, goal.Options{
		OverlayHTML: goalHTML,
		ThemeExists: goalThemeStore.Exists,
	})
	themes.RegisterNamespace(mux, "/goal/themes", "/themes/goal", goalThemeStore, func(ctx context.Context, slug string) {
		_ = goalSvc.ResetTheme(ctx, slug)
	})
	themes.Register(mux, themeStore, func(ctx context.Context, slug string) {
		_ = chatSvc.Screens().ResetTheme(ctx, slug)
	})
	donatestats.Register(ctx, mux, db, bus, botSvc, donatestats.Options{
		OverlayHTML: donateStatsHTML,
	})
	obsSvc := obs.Register(ctx, mux, db, bus, obs.Options{})
	counterThemeStore := themes.NewStoreWithBuiltIns(counterThemesDirForDB(db), counters.BuiltInThemes())
	countersSvc := counters.Register(ctx, mux, db, bus, counters.Options{
		DataDir:          dbDataDir(db),
		OverlayHTML:      counterHTML,
		DockHTML:         dockCountersHTML,
		ThemeExists:      counterThemeStore.Exists,
		Chat:             botSvc,
		OBS:              obsSvc,
		Stream:           botSvc,
		BroadcasterLogin: botSvc.BroadcasterLogin,
	})
	themes.RegisterNamespace(mux, "/counters/themes", "/themes/counters", counterThemeStore, func(ctx context.Context, slug string) {
		_ = countersSvc.ResetTheme(ctx, slug)
	})
	overlays.Register(ctx, mux, db, bus, overlays.Options{
		DataDir:          dbDataDir(db),
		EndStreamHTML:    endStreamHTML,
		RaidHTML:         raidHTML,
		OBS:              obsSvc,
		Chat:             botSvc,
		BroadcasterLogin: botSvc.BroadcasterLogin,
	})
	creditsSvc := credits.Register(ctx, mux, db, bus, credits.Options{
		DataDir:          dbDataDir(db),
		OverlayHTML:      creditsHTML,
		Bots:             chatSvc.Bots(),
		BroadcasterLogin: botSvc.BroadcasterLogin,
	})
	pollThemeStore := themes.NewStoreWithBuiltIns(pollThemesDirForDB(db), polls.BuiltInThemes())
	pollsSvc := polls.Register(ctx, mux, db, bus, tw, polls.Options{
		OverlayHTML: pollsHTML,
		ThemeExists: pollThemeStore.Exists,
	})
	themes.RegisterNamespace(mux, "/polls/themes", "/themes/polls", pollThemeStore, func(ctx context.Context, slug string) {
		_ = pollsSvc.ResetTheme(ctx, slug)
	})
	backup.Register(ctx, mux, db, bus, backup.Options{
		DataDir:    dbDataDir(db),
		AppVersion: appVersion,
	})
	media.Register(ctx, mux, db, bus, tw, botSvc, media.Options{
		DataDir:          dbDataDir(db),
		OverlayHTML:      mediaHTML,
		DockHTML:         dockMediaHTML,
		BroadcasterLogin: botSvc.BroadcasterLogin,
	})
	achSvc := achievements.Register(ctx, mux, db, bus, botSvc, achievements.Options{
		OverlayHTML: achievementsHTML,
		Bots:        chatSvc.Bots(),
		Chat:        botSvc,
	})
	creditsSvc.AddExtraProvider(achSvc)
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
	noBrowser := flag.Bool("no-browser", false, "Do not automatically open the dashboard in the browser")
	noTray := flag.Bool("no-tray", false, "Disable the system tray icon")
	flag.Parse()

	configDir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	db, err := storage.Open(databasePath(configDir))
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	ln, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler(ctx, db), ReadHeaderTimeout: 5 * time.Second}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(ln)
	}()

	dashboardURL := "http://" + address + "/"
	log.Printf("Панель: %s", dashboardURL)

	if !*noTray && tray.Supported() {
		_ = tray.Run(ctx, tray.Config{
			URL:         dashboardURL,
			Tooltip:     "Open Stream Dashboard",
			OpenBrowser: !*noBrowser,
			OnQuit:      stopSignals,
		})
	} else {
		if !*noBrowser {
			go func() { _ = tray.OpenURL(dashboardURL) }()
		}
		select {
		case <-ctx.Done():
		case err := <-serveErr:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func main() {
	log.Fatal(run())
}
