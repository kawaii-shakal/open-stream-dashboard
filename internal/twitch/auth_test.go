package twitch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
	"golang.org/x/oauth2"
)

type transport func(*http.Request) *http.Response

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func begin(t *testing.T) (*Auth, url.Values) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a := newAuth(db, "127.0.0.1:8787")
	req := httptest.NewRequest("POST", "/twitch/login", strings.NewReader("clientId=testclient123"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.start(w, req)
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme != "https" || u.Host != "id.twitch.tv" || q.Get("scope") != scope || q.Get("redirect_uri") != "http://localhost:8787/twitch/callback" || q.Get("state") == "" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatalf("bad authorization URL: %s", u)
	}
	return a, q
}

func TestLoginRefreshAndDisconnect(t *testing.T) {
	a, q := begin(t)
	expired, revoked := false, false
	a.client.Transport = transport(func(r *http.Request) *http.Response {
		if r.URL.Host != "id.twitch.tv" {
			t.Fatal("unexpected host")
		}
		switch r.URL.Path {
		case "/oauth2/token":
			if r.PostFormValue("client_id") != "testclient123" || r.PostFormValue("client_secret") != "" {
				t.Fatal("expected public client")
			}
			if r.PostFormValue("grant_type") == "refresh_token" {
				if r.PostFormValue("refresh_token") != "private1" {
					t.Fatal("wrong refresh token")
				}
				return response(200, `{"access_token":"secret2","refresh_token":"private2","expires_in":3600}`)
			}
			if r.PostFormValue("code") != "test" || oauth2.S256ChallengeFromVerifier(r.PostFormValue("code_verifier")) != q.Get("code_challenge") {
				t.Fatal("PKCE mismatch")
			}
			return response(200, `{"access_token":"secret1","refresh_token":"private1","expires_in":3600}`)
		case "/oauth2/validate":
			if expired && r.Header.Get("Authorization") == "OAuth secret1" {
				return response(401, "{}")
			}
			return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat"]}`)
		case "/oauth2/revoke":
			revoked = r.PostFormValue("token") == "secret2"
			return response(200, "{}")
		}
		t.Fatal("unexpected endpoint")
		return nil
	})
	callback := Callback + "?code=test&state=" + q.Get("state")
	a.callback(httptest.NewRecorder(), httptest.NewRequest("GET", callback, nil))
	w := httptest.NewRecorder()
	a.status(w, httptest.NewRequest("GET", "/twitch/status", nil))
	if s := w.Body.String(); !strings.Contains(s, "tester") || !strings.Contains(s, "424242") || strings.Contains(s, "secret") || strings.Contains(s, "private") {
		t.Fatalf("bad status: %s", s)
	}
	snap := a.Session()
	if !snap.Active || snap.ClientID != "testclient123" || snap.UserID != "424242" || snap.Login != "tester" || !slices.Equal(snap.Scopes, []string{"user:read:chat"}) {
		t.Fatalf("unexpected session: %+v", snap)
	}
	again := httptest.NewRecorder()
	a.callback(again, httptest.NewRequest("GET", callback, nil))
	if !strings.HasSuffix(again.Header().Get("Location"), "#expired") {
		t.Fatal("replayed callback accepted")
	}
	expired = true
	a.check(context.WithValue(t.Context(), oauth2.HTTPClient, a.client))
	if a.login != "tester" || a.token.RefreshToken != "private2" {
		t.Fatal("refresh failed")
	}
	a.logout(httptest.NewRecorder(), httptest.NewRequest("POST", "/twitch/logout", nil))
	if a.token != nil || !revoked || a.login != "" || a.userID != "" {
		t.Fatal("session still active")
	}
	if snap := a.Session(); snap.Active || snap.UserID != "" || snap.Login != "" || len(snap.Scopes) != 0 {
		t.Fatalf("session after logout = %+v", snap)
	}
}

func TestSessionProviderTokenRefreshAndCallbacks(t *testing.T) {
	a, q := begin(t)
	if _, err := a.AccessToken(t.Context()); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("AccessToken while disconnected = %v, want ErrNotConnected", err)
	}

	var events []Session
	var observedFromGetter []bool
	unsub := a.OnChange(func(s Session) {
		events = append(events, s)
		// Calling Session() inside OnChange must not deadlock.
		observedFromGetter = append(observedFromGetter, a.Session().Active)
	})
	unsubTemp := a.OnChange(func(Session) {
		t.Error("unsubscribed listener should not fire")
	})
	unsubTemp()
	unsubTemp()

	expired, refreshed := false, false
	a.client.Transport = transport(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/oauth2/token":
			if r.PostFormValue("grant_type") == "refresh_token" {
				refreshed = true
				return response(200, `{"access_token":"secret2","refresh_token":"private2","expires_in":3600}`)
			}
			return response(200, `{"access_token":"secret1","refresh_token":"private1","expires_in":3600}`)
		case "/oauth2/validate":
			if expired && r.Header.Get("Authorization") == "OAuth secret1" {
				return response(401, "{}")
			}
			return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat"]}`)
		case "/oauth2/revoke":
			return response(200, "{}")
		}
		t.Fatalf("unexpected endpoint: %s", r.URL.Path)
		return nil
	})

	a.callback(httptest.NewRecorder(), httptest.NewRequest("GET", Callback+"?code=test&state="+q.Get("state"), nil))
	if len(events) != 1 || !events[0].Active || events[0].UserID != "424242" || !observedFromGetter[0] {
		t.Fatalf("unexpected login events: %+v, getter=%v", events, observedFromGetter)
	}

	// Mutating returned Scopes slice must not affect internal state.
	snap := a.Session()
	snap.Scopes[0] = "mutated"
	if got := a.Session().Scopes; !slices.Equal(got, []string{"user:read:chat"}) {
		t.Fatalf("internal scopes mutated: %v", got)
	}

	tok, err := a.AccessToken(t.Context())
	if err != nil || tok != "secret1" {
		t.Fatalf("initial AccessToken = %q, %v; want secret1", tok, err)
	}

	// Force token expiry into the past so AccessToken triggers transparent refresh.
	expired = true
	a.mu.Lock()
	a.token.Expiry = time.Now().Add(-time.Minute)
	a.mu.Unlock()
	tok, err = a.AccessToken(t.Context())
	if err != nil || tok != "secret2" || !refreshed {
		t.Fatalf("refreshed AccessToken = %q, %v, refreshed=%v; want secret2", tok, err, refreshed)
	}

	// RefreshToken re-validates explicitly and returns current token.
	tok, err = a.RefreshToken(t.Context())
	if err != nil || tok != "secret2" {
		t.Fatalf("RefreshToken = %q, %v; want secret2", tok, err)
	}

	// Disconnect triggers inactive callback and token providers return ErrNotConnected.
	a.logout(httptest.NewRecorder(), httptest.NewRequest("POST", "/twitch/logout", nil))
	if len(events) != 2 || events[1].Active || observedFromGetter[1] {
		t.Fatalf("unexpected logout events: %+v, getter=%v", events, observedFromGetter)
	}
	if _, err := a.AccessToken(t.Context()); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("AccessToken after logout = %v, want ErrNotConnected", err)
	}
	if _, err := a.RefreshToken(t.Context()); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("RefreshToken after logout = %v, want ErrNotConnected", err)
	}

	unsub()
}

func TestCallbackRejectsWrongStateTimeoutAndDenial(t *testing.T) {
	for _, reason := range []string{"wrong", "timeout", "denied"} {
		t.Run(reason, func(t *testing.T) {
			a, q := begin(t)
			a.client.Transport = transport(func(*http.Request) *http.Response { t.Fatal("unexpected token exchange"); return nil })
			state := q.Get("state")
			params := "code=test"
			want := "#expired"
			switch reason {
			case "wrong":
				state = "forged"
			case "timeout":
				a.deadline = time.Now().Add(-time.Minute)
			case "denied":
				params = "error=access_denied"
				want = "#denied"
			}
			w := httptest.NewRecorder()
			a.callback(w, httptest.NewRequest("GET", Callback+"?"+params+"&state="+state, nil))
			if !strings.HasSuffix(w.Header().Get("Location"), want) || a.token != nil {
				t.Fatal("invalid callback accepted")
			}
		})
	}
}
