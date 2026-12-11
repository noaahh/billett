package httpapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"billett/internal/gmail"
	"billett/internal/mailpoll"
	"billett/internal/routes"
	"billett/internal/store"
)

const testHost = "journeys.example.com"

// grantPoller polls with whatever grant the resolver hands out, as the real
// Gmail client does, and reports each pass.
type grantPoller struct {
	grants gmail.Grants
	err    error
	polls  chan error
}

func (p *grantPoller) Poll(ctx context.Context) (mailpoll.Report, error) {
	_, err := p.grants.Current(ctx)
	if err == nil {
		err = p.err
	}
	p.polls <- err
	return mailpoll.Report{}, err
}

// syncBuffer collects log output written from the poller goroutine.
type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

type consentFixture struct {
	app      *Server
	handler  http.Handler
	database *store.Store
	poller   *grantPoller
	logs     *syncBuffer
}

func newConsentFixture(t *testing.T, bootstrap gmail.Credentials) *consentFixture {
	t.Helper()
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	google := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		request.ParseForm()
		if request.Form.Get("code") != "code-1" || request.Form.Get("client_secret") != "web-secret" || request.Form.Get("code_verifier") == "" {
			writer.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		json.NewEncoder(writer).Encode(map[string]any{"access_token": "access-1", "refresh_token": "refresh-1", "expires_in": 3599})
	}))
	t.Cleanup(google.Close)
	consent := gmail.NewWebConsent("web-id", "web-secret", "https://"+testHost+gmail.CallbackPath)
	consent.AuthURL = "https://accounts.example.com/auth"
	consent.TokenURL = google.URL
	grants := gmail.Grants{Web: gmail.OAuthClient{ID: "web-id", Secret: "web-secret"}, Bootstrap: bootstrap, Store: database}
	poller := &grantPoller{grants: grants, polls: make(chan error, 8)}
	logs := &syncBuffer{}
	app, err := NewWithConfig(database, routes.NewMatcher(""), Config{
		AuthUsername:     "owner",
		AuthPassword:     "strong-password",
		MailPoller:       poller,
		MailPollInterval: time.Hour,
		GmailGrants:      grants,
		GmailConsent:     consent,
	}, log.New(logs, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	return &consentFixture{app: app, handler: app.Handler(), database: database, poller: poller, logs: logs}
}

func (f *consentFixture) do(t *testing.T, method, target string, cookie *http.Cookie, authenticated bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, "https://"+testHost+target, nil)
	request.Host = testHost
	if method != http.MethodGet {
		request.Header.Set("Origin", "https://"+testHost)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if authenticated {
		request.SetBasicAuth("owner", "strong-password")
	}
	if cookie != nil {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

// begin starts a consent and returns its state and the browser's cookie.
func (f *consentFixture) begin(t *testing.T) (string, *http.Cookie) {
	t.Helper()
	response := f.do(t, http.MethodPost, "/api/gmail/connect", nil, true)
	if response.Code != http.StatusOK {
		t.Fatalf("connect: %d %s", response.Code, response.Body.String())
	}
	var body struct {
		ConsentURL string `json:"consentUrl"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	consentURL, err := url.Parse(body.ConsentURL)
	if err != nil {
		t.Fatal(err)
	}
	if consentURL.Query().Get("redirect_uri") != "https://"+testHost+gmail.CallbackPath {
		t.Fatalf("redirect_uri = %q", consentURL.Query().Get("redirect_uri"))
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != consentCookie || !cookies[0].HttpOnly || !cookies[0].Secure ||
		cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Path != gmail.CallbackPath {
		t.Fatalf("consent cookie = %+v", cookies)
	}
	return consentURL.Query().Get("state"), cookies[0]
}

func (f *consentFixture) mailPolling(t *testing.T) (int, map[string]any) {
	t.Helper()
	response := f.do(t, http.MethodGet, "/api/health", nil, false)
	var body struct {
		MailPolling map[string]any `json:"mailPolling"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return response.Code, body.MailPolling
}

func waitForPoll(t *testing.T, polls chan error) error {
	t.Helper()
	select {
	case err := <-polls:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the poller did not run")
		return nil
	}
}

func TestGmailReconnectStoresGrantAndWakesPoller(t *testing.T) {
	fixture := newConsentFixture(t, gmail.Credentials{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := fixture.app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := waitForPoll(t, fixture.poller.polls); !errors.Is(err, gmail.ErrNotConnected) {
		t.Fatalf("first poll: %v, want ErrNotConnected", err)
	}
	code, polling := fixture.mailPolling(t)
	if code != http.StatusOK || polling["state"] != "never_connected" || polling["reconnectAvailable"] != true || polling["lastError"] != nil {
		t.Fatalf("before connecting: %d %v", code, polling)
	}

	state, cookie := fixture.begin(t)
	callback := fixture.do(t, http.MethodGet, gmail.CallbackPath+"?"+url.Values{"state": {state}, "code": {"code-1"}}.Encode(), cookie, true)
	if callback.Code != http.StatusSeeOther || callback.Header().Get("Location") != "/?gmail=connected" {
		t.Fatalf("callback: %d to %q: %s", callback.Code, callback.Header().Get("Location"), callback.Body.String())
	}
	if cleared := callback.Result().Cookies(); len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Fatalf("callback did not clear the consent cookie: %+v", cleared)
	}
	if err := waitForPoll(t, fixture.poller.polls); err != nil {
		t.Fatalf("poll after connecting: %v", err)
	}

	grant, found, err := fixture.database.GmailGrant(context.Background())
	if err != nil || !found || grant.ClientID != "web-id" || grant.RefreshToken != "refresh-1" {
		t.Fatalf("stored grant = %+v, found=%v, err=%v", grant, found, err)
	}
	code, polling = fixture.mailPolling(t)
	if code != http.StatusOK || polling["state"] != "connected" || polling["grantSource"] != "dashboard" || polling["connectedAt"] == nil {
		t.Fatalf("after connecting: %d %v", code, polling)
	}

	// The consent cannot be replayed.
	replay := fixture.do(t, http.MethodGet, gmail.CallbackPath+"?"+url.Values{"state": {state}, "code": {"code-1"}}.Encode(), cookie, true)
	if !strings.HasPrefix(replay.Header().Get("Location"), "/?gmail=failed") {
		t.Fatalf("replayed callback went to %q", replay.Header().Get("Location"))
	}

	for name, output := range map[string]string{"logs": fixture.logs.String(), "callback": callback.Body.String(), "health": fmt.Sprint(polling)} {
		if strings.Contains(output, "refresh-1") || strings.Contains(output, "web-secret") {
			t.Fatalf("%s leak a secret: %s", name, output)
		}
	}
}

func TestGmailCallbackRejectsForeignOrFailedConsents(t *testing.T) {
	fixture := newConsentFixture(t, gmail.Credentials{})
	state, cookie := fixture.begin(t)
	query := url.Values{"state": {state}, "code": {"code-1"}}.Encode()

	unauthenticated := fixture.do(t, http.MethodGet, gmail.CallbackPath+"?"+query, cookie, false)
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("callback without Basic auth: %d", unauthenticated.Code)
	}
	tests := map[string]struct {
		query  string
		cookie *http.Cookie
	}{
		"no cookie":       {query: query},
		"other cookie":    {query: query, cookie: &http.Cookie{Name: consentCookie, Value: "someone-else"}},
		"no state":        {query: "code=code-1", cookie: cookie},
		"Google error":    {query: url.Values{"state": {state}, "error": {"access_denied"}}.Encode(), cookie: cookie},
		"after the error": {query: query, cookie: cookie},
		"unknown state":   {query: "state=forged&code=code-1", cookie: &http.Cookie{Name: consentCookie, Value: "forged"}},
	}
	for _, name := range []string{"no cookie", "other cookie", "no state", "Google error", "after the error", "unknown state"} {
		test := tests[name]
		response := fixture.do(t, http.MethodGet, gmail.CallbackPath+"?"+test.query, test.cookie, true)
		location, _ := url.Parse(response.Header().Get("Location"))
		if response.Code != http.StatusSeeOther || location.Query().Get("gmail") != "failed" || location.Query().Get("reason") == "" {
			t.Fatalf("%s: %d to %q", name, response.Code, response.Header().Get("Location"))
		}
	}
	if _, found, err := fixture.database.GmailGrant(context.Background()); err != nil || found {
		t.Fatalf("a rejected consent stored a grant: found=%v err=%v", found, err)
	}
}

func TestGmailConnectNeedsWebClientAndSameOrigin(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	app, err := NewWithConfig(database, routes.NewMatcher(""), Config{MailPoller: &fakeMailPoller{}, MailPollInterval: time.Hour}, log.New(&syncBuffer{}, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/gmail/connect", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("connect without a Web client: %d", response.Code)
	}

	fixture := newConsentFixture(t, gmail.Credentials{})
	request := httptest.NewRequest(http.MethodPost, "https://"+testHost+"/api/gmail/connect", nil)
	request.Host = testHost
	request.Header.Set("Origin", "https://attacker.example")
	request.SetBasicAuth("owner", "strong-password")
	crossSite := httptest.NewRecorder()
	fixture.handler.ServeHTTP(crossSite, request)
	if crossSite.Code != http.StatusForbidden {
		t.Fatalf("cross-origin connect: %d", crossSite.Code)
	}
}

func TestHealthReportsGmailConnectionStates(t *testing.T) {
	t.Run("never connected stays healthy however long it waits", func(t *testing.T) {
		fixture := newConsentFixture(t, gmail.Credentials{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fixture.app.Start(ctx)
		waitForPoll(t, fixture.poller.polls)
		fixture.app.pollMu.Lock()
		fixture.app.poll.startedAt = time.Now().Add(-5 * time.Hour)
		fixture.app.pollMu.Unlock()
		code, polling := fixture.mailPolling(t)
		if code != http.StatusOK || polling["state"] != "never_connected" || polling["healthy"] != true {
			t.Fatalf("%d %v", code, polling)
		}
		if strings.Contains(fixture.logs.String(), "mail poll:") {
			t.Fatalf("a pass without a grant was logged as a failure: %s", fixture.logs.String())
		}
	})

	t.Run("environment grant that works", func(t *testing.T) {
		fixture := newConsentFixture(t, gmail.Credentials{ClientID: "desktop-id", ClientSecret: "desktop-secret", RefreshToken: "env-token"})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fixture.app.Start(ctx)
		waitForPoll(t, fixture.poller.polls)
		code, polling := fixture.mailPolling(t)
		if code != http.StatusOK || polling["state"] != "connected" || polling["grantSource"] != "environment" || polling["lastSuccessAt"] == nil {
			t.Fatalf("%d %v", code, polling)
		}
	})

	t.Run("revoked grant fails, then goes stale", func(t *testing.T) {
		fixture := newConsentFixture(t, gmail.Credentials{ClientID: "desktop-id", ClientSecret: "desktop-secret", RefreshToken: "env-token"})
		fixture.poller.err = fmt.Errorf("refresh Gmail access token: invalid_grant")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fixture.app.Start(ctx)
		waitForPoll(t, fixture.poller.polls)
		code, polling := fixture.mailPolling(t)
		if code != http.StatusOK || polling["state"] != "failing" || !strings.Contains(fmt.Sprint(polling["lastError"]), "invalid_grant") {
			t.Fatalf("fresh failure: %d %v", code, polling)
		}
		fixture.app.pollMu.Lock()
		fixture.app.poll.startedAt = time.Now().Add(-5 * time.Hour)
		fixture.app.pollMu.Unlock()
		if code, polling = fixture.mailPolling(t); code != http.StatusServiceUnavailable || polling["state"] != "failing" {
			t.Fatalf("stale failure: %d %v", code, polling)
		}

		// Reconnecting restarts the clock and clears the old error at once.
		state, cookie := fixture.begin(t)
		fixture.poller.err = nil
		fixture.do(t, http.MethodGet, gmail.CallbackPath+"?"+url.Values{"state": {state}, "code": {"code-1"}}.Encode(), cookie, true)
		code, polling = fixture.mailPolling(t)
		if code != http.StatusOK || polling["lastError"] != nil || polling["grantSource"] != "dashboard" {
			t.Fatalf("after reconnecting: %d %v", code, polling)
		}
	})
}
