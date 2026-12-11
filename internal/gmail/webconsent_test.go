package gmail

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const testRedirectURI = "https://billett.example.com/api/gmail/callback"

// fakeTokenEndpoint plays Google's token endpoint for the web flow. It
// checks the exchange carries the Web client, the registered redirect URI and
// the verifier that matches the challenge from the consent URL.
type fakeTokenEndpoint struct {
	mu         sync.Mutex
	challenges map[string]bool
	omitToken  bool
}

func (f *fakeTokenEndpoint) expect(consentURL string) {
	parsed, _ := url.Parse(consentURL)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.challenges == nil {
		f.challenges = make(map[string]bool)
	}
	f.challenges[parsed.Query().Get("code_challenge")] = true
}

func (f *fakeTokenEndpoint) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if err := request.ParseForm(); err != nil {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	form := request.Form
	sum := sha256.Sum256([]byte(form.Get("code_verifier")))
	f.mu.Lock()
	known := f.challenges[base64.RawURLEncoding.EncodeToString(sum[:])]
	f.mu.Unlock()
	if form.Get("grant_type") != "authorization_code" || form.Get("client_id") != "web-id" ||
		form.Get("client_secret") != "web-secret" || form.Get("redirect_uri") != testRedirectURI ||
		form.Get("code") != "code-1" || !known {
		writer.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_grant"})
		return
	}
	response := map[string]any{"access_token": "access-1", "expires_in": 3599}
	if !f.omitToken {
		response["refresh_token"] = "refresh-1"
	}
	json.NewEncoder(writer).Encode(response)
}

func testWebConsent(t *testing.T, endpoint *fakeTokenEndpoint) *WebConsent {
	t.Helper()
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)
	consent := NewWebConsent("web-id", "web-secret", testRedirectURI)
	consent.AuthURL = "https://accounts.example.com/auth"
	consent.TokenURL = server.URL
	return consent
}

func TestWebConsentURLAsksForOfflineConsentWithPKCE(t *testing.T) {
	consent := testWebConsent(t, &fakeTokenEndpoint{})
	consentURL, state, err := consent.Begin()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(consentURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	want := map[string]string{
		"client_id":             "web-id",
		"redirect_uri":          testRedirectURI,
		"response_type":         "code",
		"scope":                 Scope,
		"access_type":           "offline",
		"prompt":                "consent",
		"state":                 state,
		"code_challenge_method": "S256",
	}
	for key, value := range want {
		if query.Get(key) != value {
			t.Errorf("%s = %q, want %q", key, query.Get(key), value)
		}
	}
	if query.Get("code_challenge") == "" || len(state) < 40 {
		t.Fatalf("weak consent parameters: %v", query)
	}
	if strings.Contains(consentURL, "web-secret") {
		t.Fatal("consent URL carries the client secret")
	}
}

func TestWebConsentCompletesOnceWithMatchingVerifier(t *testing.T) {
	endpoint := &fakeTokenEndpoint{}
	consent := testWebConsent(t, endpoint)
	consentURL, state, err := consent.Begin()
	if err != nil {
		t.Fatal(err)
	}
	endpoint.expect(consentURL)
	token, err := consent.Complete(context.Background(), state, "code-1")
	if err != nil {
		t.Fatal(err)
	}
	if token != "refresh-1" {
		t.Fatalf("token = %q", token)
	}
	if _, err := consent.Complete(context.Background(), state, "code-1"); err == nil {
		t.Fatal("a state completed twice")
	}
}

func TestWebConsentRejectsUnknownExpiredAndDiscardedStates(t *testing.T) {
	endpoint := &fakeTokenEndpoint{}
	consent := testWebConsent(t, endpoint)
	if _, err := consent.Complete(context.Background(), "forged", "code-1"); err == nil {
		t.Fatal("an unknown state completed")
	}

	now := time.Now()
	consent.now = func() time.Time { return now }
	consentURL, state, err := consent.Begin()
	if err != nil {
		t.Fatal(err)
	}
	endpoint.expect(consentURL)
	consent.now = func() time.Time { return now.Add(consentTTL + time.Second) }
	if _, err := consent.Complete(context.Background(), state, "code-1"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired state: err = %v", err)
	}

	consent.now = nil
	consentURL, state, err = consent.Begin()
	if err != nil {
		t.Fatal(err)
	}
	endpoint.expect(consentURL)
	consent.Discard(state)
	if _, err := consent.Complete(context.Background(), state, "code-1"); err == nil {
		t.Fatal("a discarded state completed")
	}
}

func TestWebConsentRequiresRefreshToken(t *testing.T) {
	endpoint := &fakeTokenEndpoint{omitToken: true}
	consent := testWebConsent(t, endpoint)
	consentURL, state, err := consent.Begin()
	if err != nil {
		t.Fatal(err)
	}
	endpoint.expect(consentURL)
	if _, err := consent.Complete(context.Background(), state, "code-1"); err == nil || !strings.Contains(err.Error(), "no refresh token") {
		t.Fatalf("err = %v, want no refresh token", err)
	}
}

func TestWebConsentReportsTokenEndpointErrorsWithoutSecrets(t *testing.T) {
	consent := testWebConsent(t, &fakeTokenEndpoint{})
	_, state, err := consent.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// The endpoint never saw this consent's challenge, so it rejects it.
	_, err = consent.Complete(context.Background(), state, "code-1")
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("err = %v, want invalid_grant", err)
	}
	if strings.Contains(err.Error(), "web-secret") || strings.Contains(err.Error(), "code-1") {
		t.Fatalf("error leaks a secret: %v", err)
	}
}

func TestRedirectURI(t *testing.T) {
	tests := map[string]string{
		"https://billett.lionmountain.me":    "https://billett.lionmountain.me/api/gmail/callback",
		"https://billett.lionmountain.me/":   "https://billett.lionmountain.me/api/gmail/callback",
		" http://127.0.0.1:8080 ":            "http://127.0.0.1:8080/api/gmail/callback",
		"https://example.com/billett/":       "https://example.com/billett/api/gmail/callback",
		"billett.lionmountain.me":            "",
		"ftp://billett.lionmountain.me":      "",
		"https://billett.lionmountain.me/?x": "",
		"https://user:pw@example.com":        "",
	}
	for publicURL, want := range tests {
		got, err := RedirectURI(publicURL)
		if want == "" {
			if err == nil {
				t.Errorf("%q: got %q, want an error", publicURL, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v, want %q", publicURL, got, err, want)
		}
	}
}
