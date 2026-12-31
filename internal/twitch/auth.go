package twitch

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
	"golang.org/x/oauth2"
)

const (
	Callback               = "/twitch/callback"
	ScopeReadChat          = "user:read:chat"
	ScopeWriteChat         = "user:write:chat"
	ScopeReadRedemptions   = "channel:read:redemptions"
	ScopeManageRedemptions = "channel:manage:redemptions"
	ScopeReadFollowers     = "moderator:read:followers"
	ScopeReadSubs          = "channel:read:subscriptions"
	ScopeReadBits          = "bits:read"
	ScopeReadPolls         = "channel:read:polls"
	ScopeReadPredictions   = "channel:read:predictions"
	scope                  = ScopeReadChat
	issuer                 = "https://id.twitch.tv/oauth2"
	clientKey              = "twitch.client"
	tokenKey               = "twitch.session"
)

// DefaultClientID may be set at build time via -ldflags "-X github.com/kawaii-shakal/open-stream-dashboard/internal/twitch.DefaultClientID=..."
// for one-click Public PKCE login without creating a developer app.
var DefaultClientID = ""

var (
	ErrNotConnected = errors.New("twitch not connected")
	validID         = regexp.MustCompile(`^[a-zA-Z0-9]{10,64}$`)
	upgradeScopes   = map[string]bool{
		ScopeWriteChat:         true,
		ScopeReadRedemptions:   true,
		ScopeManageRedemptions: true,
		ScopeReadFollowers:     true,
		ScopeReadSubs:          true,
		ScopeReadBits:          true,
		ScopeReadPolls:         true,
		ScopeReadPredictions:   true,
	}
)

// Session describes the currently connected Twitch identity without exposing credentials.
type Session struct {
	ClientID string
	UserID   string
	Login    string
	Scopes   []string
	Active   bool
}

func (s Session) HasScope(target string) bool {
	return slices.Contains(s.Scopes, target)
}

type Auth struct {
	mu                  sync.Mutex
	db                  *sql.DB
	client              *http.Client
	panel               string
	defaultClientID     string
	config              oauth2.Config
	state, verifier     string
	upgrading           bool
	deadline, nextCheck time.Time
	token               *oauth2.Token
	userID              string
	login, problem      string
	scopes              []string
	lastNotified        Session
	nextListener        uint64
	listeners           map[uint64]func(Session)
}

func Register(ctx context.Context, mux *http.ServeMux, db *sql.DB, address string) *Auth {
	a := newAuth(db, address)
	if err := a.restore(ctx); err != nil {
		a.problem = "storage"
	}
	mux.HandleFunc("GET /twitch/status", a.status)
	mux.HandleFunc("POST /twitch/login", a.start)
	mux.HandleFunc("POST /twitch/upgrade", a.upgrade)
	mux.HandleFunc("GET "+Callback, a.callback)
	mux.HandleFunc("POST /twitch/logout", a.logout)
	go a.monitor(ctx)
	return a
}

func resolveDefaultClientID() string {
	for _, candidate := range []string{DefaultClientID, os.Getenv("OSD_TWITCH_CLIENT_ID")} {
		id := strings.TrimSpace(candidate)
		if validID.MatchString(id) {
			return id
		}
	}
	return ""
}

func newAuth(db *sql.DB, address string) *Auth {
	_, port, _ := net.SplitHostPort(address)
	def := resolveDefaultClientID()
	return &Auth{
		db:              db,
		panel:           "http://" + address + "/",
		defaultClientID: def,
		client:          &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		config: oauth2.Config{
			ClientID:    def,
			RedirectURL: "http://localhost:" + port + Callback,
			Scopes:      []string{scope},
			Endpoint:    oauth2.Endpoint{AuthURL: issuer + "/authorize", TokenURL: issuer + "/token", AuthStyle: oauth2.AuthStyleInParams},
		},
	}
}

// Session returns a copy of the current Twitch session state without exposing tokens.
func (a *Auth) Session() Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snapshotLocked()
}

// AccessToken returns a valid access token, refreshing it if missing or expiring within a minute.
func (a *Auth) AccessToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	if a.token == nil {
		a.mu.Unlock()
		return "", ErrNotConnected
	}
	if a.token.AccessToken == "" || (!a.token.Expiry.IsZero() && time.Until(a.token.Expiry) < time.Minute) {
		a.check(context.WithValue(ctx, oauth2.HTTPClient, a.client))
	}
	snap, listeners := a.takeNotifyLocked()
	var token string
	if a.token != nil {
		token = a.token.AccessToken
	}
	a.mu.Unlock()
	notify(snap, listeners)
	if token == "" {
		return "", ErrNotConnected
	}
	return token, nil
}

// RefreshToken forces a validation/refresh check against Twitch and returns the updated access token.
func (a *Auth) RefreshToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	if a.token == nil {
		a.mu.Unlock()
		return "", ErrNotConnected
	}
	a.check(context.WithValue(ctx, oauth2.HTTPClient, a.client))
	snap, listeners := a.takeNotifyLocked()
	var token string
	if a.token != nil {
		token = a.token.AccessToken
	}
	a.mu.Unlock()
	notify(snap, listeners)
	if token == "" {
		return "", ErrNotConnected
	}
	return token, nil
}

// OnChange registers a listener invoked whenever the visible session state changes.
func (a *Auth) OnChange(fn func(Session)) func() {
	if fn == nil {
		return func() {}
	}
	a.mu.Lock()
	if a.listeners == nil {
		a.listeners = make(map[uint64]func(Session))
	}
	a.nextListener++
	id := a.nextListener
	a.listeners[id] = fn
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		delete(a.listeners, id)
		a.mu.Unlock()
	}
}

func (a *Auth) snapshotLocked() Session {
	return Session{
		ClientID: a.config.ClientID,
		UserID:   a.userID,
		Login:    a.login,
		Scopes:   slices.Clone(a.scopes),
		Active:   a.token != nil && a.login != "",
	}
}

func (a *Auth) takeNotifyLocked() (Session, []func(Session)) {
	snap := a.snapshotLocked()
	if snap.Active == a.lastNotified.Active &&
		snap.ClientID == a.lastNotified.ClientID &&
		snap.UserID == a.lastNotified.UserID &&
		snap.Login == a.lastNotified.Login &&
		slices.Equal(snap.Scopes, a.lastNotified.Scopes) {
		return Session{}, nil
	}
	a.lastNotified = Session{
		ClientID: snap.ClientID,
		UserID:   snap.UserID,
		Login:    snap.Login,
		Scopes:   slices.Clone(snap.Scopes),
		Active:   snap.Active,
	}
	if len(a.listeners) == 0 {
		return Session{}, nil
	}
	out := make([]func(Session), 0, len(a.listeners))
	for _, fn := range a.listeners {
		out = append(out, fn)
	}
	return snap, out
}

func notify(snap Session, listeners []func(Session)) {
	for _, fn := range listeners {
		fn(Session{
			ClientID: snap.ClientID,
			UserID:   snap.UserID,
			Login:    snap.Login,
			Scopes:   slices.Clone(snap.Scopes),
			Active:   snap.Active,
		})
	}
}

// HasScope reports whether the active session has been granted target.
func (a *Auth) HasScope(target string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.token != nil && a.login != "" && slices.Contains(a.scopes, target)
}

func (a *Auth) status(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	scopes := slices.Clone(a.scopes)
	if scopes == nil {
		scopes = []string{}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"clientId":           a.config.ClientID,
		"userId":             a.userID,
		"login":              a.login,
		"problem":            a.problem,
		"session":            a.token != nil,
		"scopes":             scopes,
		"hasDefaultClient":   a.defaultClientID != "",
		"usingDefaultClient": a.defaultClientID != "" && a.config.ClientID == a.defaultClientID,
	})
}

func (a *Auth) back(w http.ResponseWriter, r *http.Request, result string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, a.panel+"#"+result, http.StatusSeeOther)
}

func (a *Auth) start(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	id := strings.TrimSpace(r.PostFormValue("clientId"))
	useDefault := r.PostFormValue("useDefault") == "1"
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != nil {
		a.back(w, r, "invalid")
		return
	}
	if (id == "" || useDefault) && a.defaultClientID != "" {
		id = a.defaultClientID
		if err := storage.Set(r.Context(), a.db, clientKey, ""); err != nil {
			a.back(w, r, "storage")
			return
		}
	} else {
		if !validID.MatchString(id) {
			a.back(w, r, "invalid")
			return
		}
		if err := storage.Set(r.Context(), a.db, clientKey, id); err != nil {
			a.back(w, r, "storage")
			return
		}
	}
	a.config.ClientID = id
	a.state = rand.Text()
	a.verifier = oauth2.GenerateVerifier()
	a.upgrading = false
	a.deadline = time.Now().Add(10 * time.Minute)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, a.config.AuthCodeURL(a.state, oauth2.S256ChallengeOption(a.verifier), oauth2.SetAuthURLParam("force_verify", "true")), http.StatusSeeOther)
}

func (a *Auth) upgrade(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	fields := strings.Fields(r.PostFormValue("scope"))
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(fields) == 0 || a.config.ClientID == "" {
		a.back(w, r, "invalid")
		return
	}
	seen := map[string]bool{ScopeReadChat: true}
	for _, s := range fields {
		if !upgradeScopes[s] {
			a.back(w, r, "invalid")
			return
		}
		seen[s] = true
	}
	for _, s := range a.scopes {
		if s != "" {
			seen[s] = true
		}
	}
	merged := make([]string, 0, len(seen))
	for s := range seen {
		merged = append(merged, s)
	}
	sort.Strings(merged)

	cfg := a.config
	cfg.Scopes = merged
	a.state = rand.Text()
	a.verifier = oauth2.GenerateVerifier()
	a.upgrading = a.token != nil
	a.deadline = time.Now().Add(10 * time.Minute)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, cfg.AuthCodeURL(a.state, oauth2.S256ChallengeOption(a.verifier), oauth2.SetAuthURLParam("force_verify", "true")), http.StatusSeeOther)
}

func (a *Auth) callback(w http.ResponseWriter, r *http.Request) {
	problem, snap, listeners := a.handleCallback(r)
	notify(snap, listeners)
	a.back(w, r, problem)
}

func (a *Auth) handleCallback(r *http.Request) (string, Session, []func(Session)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	q := r.URL.Query()
	if r.Method != http.MethodGet || a.state == "" || q.Get("state") != a.state || time.Now().After(a.deadline) {
		a.upgrading = false
		return "expired", Session{}, nil
	}
	verifier := a.verifier
	upgrading := a.upgrading && a.token != nil
	a.state, a.verifier, a.upgrading = "", "", false
	if q.Get("error") != "" || q.Get("code") == "" {
		return "denied", Session{}, nil
	}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, a.client)
	token, err := a.config.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(verifier))
	if err != nil || token.RefreshToken == "" {
		return "exchange", Session{}, nil
	}
	prevToken, prevUserID, prevLogin, prevScopes, prevProblem, prevNextCheck := a.token, a.userID, a.login, slices.Clone(a.scopes), a.problem, a.nextCheck
	a.token = token
	a.check(ctx)
	if upgrading && a.token == nil {
		a.token = prevToken
		a.userID = prevUserID
		a.login = prevLogin
		a.scopes = prevScopes
		a.problem = prevProblem
		a.nextCheck = prevNextCheck
		return "exchange", Session{}, nil
	}
	if a.token != nil && a.save(ctx) != nil {
		a.problem = "storage"
	}
	snap, listeners := a.takeNotifyLocked()
	return a.problem, snap, listeners
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	token := a.token
	clientID := a.config.ClientID
	if err := a.clear(r.Context()); err != nil {
		a.mu.Unlock()
		a.back(w, r, "storage")
		return
	}
	snap, listeners := a.takeNotifyLocked()
	a.mu.Unlock()
	notify(snap, listeners)
	if token != nil {
		resp, err := a.client.PostForm(issuer+"/revoke", url.Values{"client_id": {clientID}, "token": {token.AccessToken}})
		if err != nil {
			a.back(w, r, "local")
			return
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			a.back(w, r, "local")
			return
		}
	}
	a.back(w, r, "logout")
}

func (a *Auth) clear(ctx context.Context) error {
	if err := storage.Set(ctx, a.db, tokenKey, ""); err != nil {
		return err
	}
	a.state, a.verifier, a.userID, a.login, a.problem = "", "", "", "", ""
	a.scopes = nil
	a.token = nil
	return nil
}

func (a *Auth) restore(ctx context.Context) error {
	id, err := storage.Get(ctx, a.db, clientKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if id != "" {
		a.config.ClientID = id
	}
	saved, err := storage.Get(ctx, a.db, tokenKey)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && saved == "") {
		return nil
	}
	if err != nil {
		return err
	}
	token, err := unseal(saved)
	if err != nil {
		return err
	}
	a.token = token
	return nil
}

func (a *Auth) monitor(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		var (
			snap      Session
			listeners []func(Session)
		)
		a.mu.Lock()
		if a.token != nil && !time.Now().Before(a.nextCheck) {
			a.check(context.WithValue(ctx, oauth2.HTTPClient, a.client))
			snap, listeners = a.takeNotifyLocked()
		}
		a.mu.Unlock()
		notify(snap, listeners)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// check runs under mu so only one refresh can consume a rotating refresh token.
func (a *Auth) check(ctx context.Context) {
	a.userID = ""
	a.login = ""
	a.scopes = nil
	a.problem = "network"
	a.nextCheck = time.Time{}
	for attempt := 0; attempt < 2; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/validate", nil)
		req.Header.Set("Authorization", "OAuth "+a.token.AccessToken)
		resp, err := a.client.Do(req)
		if err != nil {
			return
		}
		var user struct {
			ClientID string `json:"client_id"`
			UserID   string `json:"user_id"`
			Login    string
			Scopes   []string
		}
		if resp.StatusCode == http.StatusOK {
			err = json.NewDecoder(resp.Body).Decode(&user)
		}
		resp.Body.Close()
		if err != nil {
			return
		}
		if resp.StatusCode == http.StatusOK && user.ClientID == a.config.ClientID && user.Login != "" && slices.Contains(user.Scopes, scope) {
			a.userID = user.UserID
			a.login = user.Login
			a.scopes = slices.Clone(user.Scopes)
			a.nextCheck = time.Now().Add(59 * time.Minute)
			if !a.token.Expiry.IsZero() && a.token.Expiry.Before(a.nextCheck) {
				a.nextCheck = a.token.Expiry
			}
			a.problem = ""
			return
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusUnauthorized {
			return
		}
		if resp.StatusCode == http.StatusOK || attempt > 0 {
			break
		}
		refreshed, err := a.config.TokenSource(ctx, &oauth2.Token{RefreshToken: a.token.RefreshToken}).Token()
		if err != nil {
			var e *oauth2.RetrieveError
			if errors.As(err, &e) && (e.Response.StatusCode == 400 || e.Response.StatusCode == 401) {
				break
			}
			return
		}
		a.token = refreshed
		if err := a.save(ctx); err != nil {
			a.problem = "storage"
			return
		}
	}
	if err := a.clear(ctx); err != nil {
		a.problem = "storage"
		return
	}
	a.problem = "expired"
}

func (a *Auth) save(ctx context.Context) error {
	saved, err := seal(a.token)
	if err != nil || saved == "" {
		return err
	}
	return storage.Set(ctx, a.db, tokenKey, saved)
}
