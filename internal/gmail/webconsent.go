package gmail

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// CallbackPath is where Google sends the browser back after consent in the
// dashboard's flow. The Web application OAuth client lists the public URL
// plus this path as its authorized redirect URI.
const CallbackPath = "/api/gmail/callback"

const (
	// consentTTL bounds how long a started consent can be finished. Google's
	// own codes expire after minutes, so a longer wait buys nothing.
	consentTTL = 10 * time.Minute
	// maxPendingConsents caps the in-memory states. Starting a consent needs
	// the dashboard login, so this only guards against a stuck client.
	maxPendingConsents = 32
)

// RedirectURI builds the redirect URI for a public base URL such as
// https://billett.example.com. Google needs it to match the registered URI
// exactly, so a trailing slash is dropped.
func RedirectURI(publicURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(publicURL))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("BILLETT_PUBLIC_URL must be an absolute http(s) URL such as https://billett.example.com")
	}
	return strings.TrimSuffix(parsed.String(), "/") + CallbackPath, nil
}

// WebConsent runs Google's OAuth flow for web server apps from the
// dashboard: the browser leaves for Google's consent screen and comes back
// to RedirectURI. It needs an OAuth client of type "Web application",
// because a Desktop client only accepts loopback redirects. Each consent
// carries a single-use state and its own PKCE verifier, both kept here in
// memory, so a restart abandons consents in progress.
type WebConsent struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
	AuthURL      string
	TokenURL     string
	HTTPClient   *http.Client
	// now is replaceable so tests can expire a state.
	now func() time.Time

	mu      sync.Mutex
	pending map[string]pendingConsent
}

type pendingConsent struct {
	verifier string
	expires  time.Time
}

func NewWebConsent(clientID, clientSecret, redirectURI string) *WebConsent {
	return &WebConsent{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURI:  redirectURI,
		AuthURL:      DefaultAuthURL,
		TokenURL:     DefaultTokenURL,
		HTTPClient:   &http.Client{Timeout: 30 * time.Second},
	}
}

// Begin starts a consent and returns Google's consent URL with the state the
// callback has to bring back.
func (w *WebConsent) Begin() (consentURL, state string, err error) {
	state = randomToken()
	verifier := randomToken()
	consentURL, err = buildConsentURL(w.AuthURL, w.ClientID, w.RedirectURI, state, verifier)
	if err != nil {
		return "", "", err
	}
	now := w.clock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending == nil {
		w.pending = make(map[string]pendingConsent)
	}
	for key, consent := range w.pending {
		if now.After(consent.expires) {
			delete(w.pending, key)
		}
	}
	if len(w.pending) >= maxPendingConsents {
		return "", "", fmt.Errorf("too many Gmail consents in progress; try again in a few minutes")
	}
	w.pending[state] = pendingConsent{verifier: verifier, expires: now.Add(consentTTL)}
	return consentURL, state, nil
}

// Complete finishes the consent that state names and returns the refresh
// token. A state works once, whatever the outcome.
func (w *WebConsent) Complete(ctx context.Context, state, code string) (string, error) {
	w.mu.Lock()
	consent, found := w.pending[state]
	delete(w.pending, state)
	w.mu.Unlock()
	if !found || w.clock().After(consent.expires) {
		return "", fmt.Errorf("the consent expired or was already used; start the reconnect again")
	}
	if code == "" {
		return "", fmt.Errorf("Google's callback has no code")
	}
	refreshToken, err := exchangeCode(ctx, w.HTTPClient, w.TokenURL, w.ClientID, w.ClientSecret, code, consent.verifier, w.RedirectURI)
	if errors.Is(err, errNoRefreshToken) {
		return "", errors.New("Google returned no refresh token; remove billett under Third-party access in the Google account and reconnect")
	}
	return refreshToken, err
}

// Discard drops a started consent, for a callback that reports an error.
func (w *WebConsent) Discard(state string) {
	w.mu.Lock()
	delete(w.pending, state)
	w.mu.Unlock()
}

func (w *WebConsent) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}
