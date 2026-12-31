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

func TestProgressiveScopeUpgradePreservesSessionOnCancelAndGrantsWriteScope(t *testing.T) {
	a, q := begin(t)
	grantedWrite := false
	var changes []Session
	unsub := a.OnChange(func(s Session) {
		changes = append(changes, s)
	})
	defer unsub()

	a.client.Transport = transport(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/oauth2/token":
			if grantedWrite {
				return response(200, `{"access_token":"secret-write","refresh_token":"refresh-write","expires_in":3600}`)
			}
			return response(200, `{"access_token":"secret-read","refresh_token":"refresh-read","expires_in":3600}`)
		case "/oauth2/validate":
			if r.Header.Get("Authorization") == "OAuth secret-write" {
				return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat","user:write:chat"]}`)
			}
			return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat"]}`)
		}
		t.Fatalf("unexpected endpoint: %s", r.URL.Path)
		return nil
	})

	// Initial login grants read scope only.
	a.callback(httptest.NewRecorder(), httptest.NewRequest("GET", Callback+"?code=init&state="+q.Get("state"), nil))
	if a.HasScope(ScopeWriteChat) || !a.HasScope(ScopeReadChat) {
		t.Fatalf("unexpected initial scopes: %v", a.Session().Scopes)
	}

	// Unknown scope is rejected.
	badReq := httptest.NewRequest("POST", "/twitch/upgrade", strings.NewReader("scope=unknown:scope"))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	bw := httptest.NewRecorder()
	a.upgrade(bw, badReq)
	if !strings.HasSuffix(bw.Header().Get("Location"), "#invalid") {
		t.Fatalf("bad upgrade redirect = %q, want #invalid", bw.Header().Get("Location"))
	}

	// Request user:write:chat upgrade.
	upReq := httptest.NewRequest("POST", "/twitch/upgrade", strings.NewReader("scope="+ScopeWriteChat))
	upReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	uw := httptest.NewRecorder()
	a.upgrade(uw, upReq)
	u, err := url.Parse(uw.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	scopesParam := u.Query().Get("scope")
	if !strings.Contains(scopesParam, ScopeReadChat) || !strings.Contains(scopesParam, ScopeWriteChat) {
		t.Fatalf("upgrade authorize scopes = %q, want both read and write", scopesParam)
	}

	// Denying upgrade preserves active read-only session.
	dw := httptest.NewRecorder()
	a.callback(dw, httptest.NewRequest("GET", Callback+"?error=access_denied&state="+u.Query().Get("state"), nil))
	if !strings.HasSuffix(dw.Header().Get("Location"), "#denied") || !a.Session().Active || a.Session().Login != "tester" {
		t.Fatalf("denied upgrade broke active session: loc=%q session=%+v", dw.Header().Get("Location"), a.Session())
	}

	// Regular config.Scopes stays read-only.
	if !slices.Equal(a.config.Scopes, []string{ScopeReadChat}) {
		t.Fatalf("config.Scopes mutated to %v", a.config.Scopes)
	}

	// Accepting upgrade adds user:write:chat, emits OnChange, and exposes scopes in /twitch/status.
	grantedWrite = true
	uw2 := httptest.NewRecorder()
	upReq2 := httptest.NewRequest("POST", "/twitch/upgrade", strings.NewReader("scope="+ScopeWriteChat))
	upReq2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	a.upgrade(uw2, upReq2)
	u2, _ := url.Parse(uw2.Header().Get("Location"))
	cw := httptest.NewRecorder()
	a.callback(cw, httptest.NewRequest("GET", Callback+"?code=ok&state="+u2.Query().Get("state"), nil))
	if !a.HasScope(ScopeWriteChat) || !a.Session().HasScope(ScopeWriteChat) {
		t.Fatalf("expected write scope after upgrade, got %v", a.Session().Scopes)
	}
	if len(changes) < 2 || !changes[len(changes)-1].HasScope(ScopeWriteChat) {
		t.Fatalf("expected OnChange with write scope, got %+v", changes)
	}
	sw := httptest.NewRecorder()
	a.status(sw, httptest.NewRequest("GET", "/twitch/status", nil))
	if !strings.Contains(sw.Body.String(), `"user:write:chat"`) || strings.Contains(sw.Body.String(), "secret") {
		t.Fatalf("unexpected status JSON: %s", sw.Body.String())
	}
}

func TestProgressiveScopeUpgradeAddsRedemptionsScope(t *testing.T) {
	a, q := begin(t)
	stage := 0
	a.client.Transport = transport(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/oauth2/token":
			switch stage {
			case 0:
				return response(200, `{"access_token":"tok-read","refresh_token":"ref-read","expires_in":3600}`)
			case 1:
				return response(200, `{"access_token":"tok-write","refresh_token":"ref-write","expires_in":3600}`)
			default:
				return response(200, `{"access_token":"tok-redemp","refresh_token":"ref-redemp","expires_in":3600}`)
			}
		case "/oauth2/validate":
			switch r.Header.Get("Authorization") {
			case "OAuth tok-read":
				return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat"]}`)
			case "OAuth tok-write":
				return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat","user:write:chat"]}`)
			default:
				return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat","user:write:chat","channel:read:redemptions"]}`)
			}
		}
		t.Fatalf("unexpected endpoint: %s", r.URL.Path)
		return nil
	})

	a.callback(httptest.NewRecorder(), httptest.NewRequest("GET", Callback+"?code=init&state="+q.Get("state"), nil))

	stage = 1
	upWrite := httptest.NewRequest("POST", "/twitch/upgrade", strings.NewReader("scope="+ScopeWriteChat))
	upWrite.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ww := httptest.NewRecorder()
	a.upgrade(ww, upWrite)
	wu, _ := url.Parse(ww.Header().Get("Location"))
	a.callback(httptest.NewRecorder(), httptest.NewRequest("GET", Callback+"?code=w&state="+wu.Query().Get("state"), nil))

	stage = 2
	upRedemp := httptest.NewRequest("POST", "/twitch/upgrade", strings.NewReader("scope="+ScopeReadRedemptions))
	upRedemp.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rw := httptest.NewRecorder()
	a.upgrade(rw, upRedemp)
	ru, _ := url.Parse(rw.Header().Get("Location"))
	scopesParam := ru.Query().Get("scope")
	for _, want := range []string{ScopeReadChat, ScopeWriteChat, ScopeReadRedemptions} {
		if !strings.Contains(scopesParam, want) {
			t.Fatalf("redemption upgrade scopes = %q, missing %s", scopesParam, want)
		}
	}
	a.callback(httptest.NewRecorder(), httptest.NewRequest("GET", Callback+"?code=r&state="+ru.Query().Get("state"), nil))
	if !a.HasScope(ScopeReadChat) || !a.HasScope(ScopeWriteChat) || !a.HasScope(ScopeReadRedemptions) {
		t.Fatalf("expected all 3 scopes after upgrade, got %v", a.Session().Scopes)
	}
}

func TestDefaultClientIDAllowsOneClickLoginAndCustomOverride(t *testing.T) {
	prev := DefaultClientID
	DefaultClientID = "defaultclient12345"
	defer func() { DefaultClientID = prev }()

	db, err := storage.Open(filepath.Join(t.TempDir(), "twitch-default.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := newAuth(db, "127.0.0.1:8787")
	if err := a.restore(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Status exposes default flags without requiring user input.
	sw := httptest.NewRecorder()
	a.status(sw, httptest.NewRequest(http.MethodGet, "/twitch/status", nil))
	if !strings.Contains(sw.Body.String(), `"hasDefaultClient":true`) || !strings.Contains(sw.Body.String(), `"usingDefaultClient":true`) {
		t.Fatalf("unexpected status JSON: %s", sw.Body.String())
	}

	// Empty clientId uses DefaultClientID for one-click login.
	req := httptest.NewRequest(http.MethodPost, "/twitch/login", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lw := httptest.NewRecorder()
	a.start(lw, req)
	u, err := url.Parse(lw.Header().Get("Location"))
	if err != nil || u.Query().Get("client_id") != "defaultclient12345" {
		t.Fatalf("one-click login redirect = %q, err=%v", lw.Header().Get("Location"), err)
	}

	// Custom override persists in SQLite and takes precedence on restore.
	customReq := httptest.NewRequest(http.MethodPost, "/twitch/login", strings.NewReader("clientId=customoverride9876"))
	customReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cw := httptest.NewRecorder()
	a.start(cw, customReq)
	u2, err := url.Parse(cw.Header().Get("Location"))
	if err != nil || u2.Query().Get("client_id") != "customoverride9876" {
		t.Fatalf("custom override redirect = %q, err=%v", cw.Header().Get("Location"), err)
	}
	a2 := newAuth(db, "127.0.0.1:8787")
	if err := a2.restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a2.config.ClientID != "customoverride9876" {
		t.Fatalf("restored clientId = %q, want customoverride9876", a2.config.ClientID)
	}

	// useDefault=1 clears override and reverts to DefaultClientID.
	resetReq := httptest.NewRequest(http.MethodPost, "/twitch/login", strings.NewReader("useDefault=1"))
	resetReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rw := httptest.NewRecorder()
	a2.start(rw, resetReq)
	u3, _ := url.Parse(rw.Header().Get("Location"))
	if u3.Query().Get("client_id") != "defaultclient12345" {
		t.Fatalf("reset login redirect = %q", rw.Header().Get("Location"))
	}
}

func TestUpgradeAcceptsScopeBundleAndRejectsUnknownTokens(t *testing.T) {
	a, q := begin(t)
	a.client.Transport = transport(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/oauth2/token":
			return response(200, `{"access_token":"secret-bundle","refresh_token":"refresh-bundle","expires_in":3600}`)
		case "/oauth2/validate":
			return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat","moderator:read:followers","channel:read:subscriptions","bits:read","channel:read:redemptions"]}`)
		}
		t.Fatalf("unexpected endpoint: %s", r.URL.Path)
		return nil
	})
	a.callback(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, Callback+"?code=init&state="+q.Get("state"), nil))

	bundle := strings.Join([]string{ScopeReadFollowers, ScopeReadSubs, ScopeReadBits, ScopeReadRedemptions}, " ")
	form := url.Values{"scope": {bundle}}
	req := httptest.NewRequest(http.MethodPost, "/twitch/upgrade", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.upgrade(w, req)
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	if strings.HasSuffix(u.String(), "#invalid") {
		t.Fatalf("expected valid scope bundle redirect, got %s", u)
	}
	gotScopes := strings.Fields(u.Query().Get("scope"))
	for _, want := range []string{ScopeReadChat, ScopeReadFollowers, ScopeReadSubs, ScopeReadBits, ScopeReadRedemptions} {
		if !slices.Contains(gotScopes, want) {
			t.Fatalf("upgrade scope URL %q missing %s", u.Query().Get("scope"), want)
		}
	}

	// Reject empty and unknown tokens inside a bundle.
	for _, bad := range []string{"", "   ", ScopeReadFollowers + " channel:manage:broadcast", "unknown:scope"} {
		badReq := httptest.NewRequest(http.MethodPost, "/twitch/upgrade", strings.NewReader(url.Values{"scope": {bad}}.Encode()))
		badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		bw := httptest.NewRecorder()
		a.upgrade(bw, badReq)
		if !strings.HasSuffix(bw.Header().Get("Location"), "#invalid") {
			t.Fatalf("upgrade(%q) redirect = %q, want #invalid", bad, bw.Header().Get("Location"))
		}
	}

	// Completing the valid callback grants all requested scopes.
	a.callback(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, Callback+"?code=bundle&state="+u.Query().Get("state"), nil))
	for _, want := range []string{ScopeReadChat, ScopeReadFollowers, ScopeReadSubs, ScopeReadBits, ScopeReadRedemptions} {
		if !a.HasScope(want) {
			t.Fatalf("missing scope %s after bundle upgrade; got %v", want, a.Session().Scopes)
		}
	}
}

func TestProgressiveScopeUpgradeAddsPollsAndPredictionsScopes(t *testing.T) {
	a, q := begin(t)
	upgraded := false
	a.client.Transport = transport(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/oauth2/token":
			if upgraded {
				return response(200, `{"access_token":"tok-polls","refresh_token":"ref-polls","expires_in":3600}`)
			}
			return response(200, `{"access_token":"tok-read","refresh_token":"ref-read","expires_in":3600}`)
		case "/oauth2/validate":
			if r.Header.Get("Authorization") == "OAuth tok-polls" {
				return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat","channel:read:polls","channel:read:predictions"]}`)
			}
			return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat"]}`)
		}
		t.Fatalf("unexpected endpoint: %s", r.URL.Path)
		return nil
	})
	a.callback(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, Callback+"?code=init&state="+q.Get("state"), nil))

	bundle := ScopeReadPolls + " " + ScopeReadPredictions
	req := httptest.NewRequest(http.MethodPost, "/twitch/upgrade", strings.NewReader(url.Values{"scope": {bundle}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.upgrade(w, req)
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	gotScopes := strings.Fields(u.Query().Get("scope"))
	for _, want := range []string{ScopeReadChat, ScopeReadPolls, ScopeReadPredictions} {
		if !slices.Contains(gotScopes, want) {
			t.Fatalf("upgrade scope URL %q missing %s", u.Query().Get("scope"), want)
		}
	}
	if !slices.Equal(a.config.Scopes, []string{ScopeReadChat}) {
		t.Fatalf("config.Scopes mutated to %v", a.config.Scopes)
	}

	upgraded = true
	a.callback(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, Callback+"?code=polls&state="+u.Query().Get("state"), nil))
	for _, want := range []string{ScopeReadChat, ScopeReadPolls, ScopeReadPredictions} {
		if !a.HasScope(want) {
			t.Fatalf("missing scope %s after polls upgrade; got %v", want, a.Session().Scopes)
		}
	}
}

func TestProgressiveScopeUpgradeAddsManageRedemptionsScope(t *testing.T) {
	a, q := begin(t)
	upgraded := false
	a.client.Transport = transport(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/oauth2/token":
			if upgraded {
				return response(200, `{"access_token":"tok-manage","refresh_token":"ref-manage","expires_in":3600}`)
			}
			return response(200, `{"access_token":"tok-read","refresh_token":"ref-read","expires_in":3600}`)
		case "/oauth2/validate":
			if r.Header.Get("Authorization") == "OAuth tok-manage" {
				return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat","channel:manage:redemptions"]}`)
			}
			return response(200, `{"client_id":"testclient123","user_id":"424242","login":"tester","scopes":["user:read:chat"]}`)
		}
		t.Fatalf("unexpected endpoint: %s", r.URL.Path)
		return nil
	})
	a.callback(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, Callback+"?code=init&state="+q.Get("state"), nil))

	req := httptest.NewRequest(http.MethodPost, "/twitch/upgrade", strings.NewReader(url.Values{"scope": {ScopeManageRedemptions}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.upgrade(w, req)
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	gotScopes := strings.Fields(u.Query().Get("scope"))
	for _, want := range []string{ScopeReadChat, ScopeManageRedemptions} {
		if !slices.Contains(gotScopes, want) {
			t.Fatalf("upgrade scope URL %q missing %s", u.Query().Get("scope"), want)
		}
	}
	upgraded = true
	a.callback(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, Callback+"?code=manage&state="+u.Query().Get("state"), nil))
	if !a.HasScope(ScopeManageRedemptions) {
		t.Fatalf("expected %s after upgrade, got %v", ScopeManageRedemptions, a.Session().Scopes)
	}
}
