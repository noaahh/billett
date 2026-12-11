package httpapp

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"billett/internal/gmail"
	"billett/internal/model"
)

// consentCookie binds a started consent to the browser that started it, so
// a callback link crafted elsewhere cannot complete it.
const consentCookie = "billett_gmail_consent"

// beginGmailConsent answers with Google's consent URL instead of redirecting:
// the dashboard calls it with fetch, which keeps the start a same-origin POST,
// and then navigates there itself.
func (s *Server) beginGmailConsent(writer http.ResponseWriter, request *http.Request) {
	if s.gmailConsent == nil {
		writeError(writer, http.StatusNotFound, fmt.Errorf("no Gmail Web application client is configured"))
		return
	}
	consentURL, state, err := s.gmailConsent.Begin()
	if err != nil {
		writeError(writer, http.StatusServiceUnavailable, err)
		return
	}
	http.SetCookie(writer, s.consentCookie(state, 600))
	writeJSON(writer, http.StatusOK, map[string]any{"consentUrl": consentURL})
}

// finishGmailConsent is where Google sends the browser back. It sits behind
// the dashboard's Basic auth like every other route: the browser resends the
// cached credentials to the same origin on that navigation.
func (s *Server) finishGmailConsent(writer http.ResponseWriter, request *http.Request) {
	if s.gmailConsent == nil {
		writeError(writer, http.StatusNotFound, fmt.Errorf("no Gmail Web application client is configured"))
		return
	}
	http.SetCookie(writer, s.consentCookie("", -1))
	query := request.URL.Query()
	state := query.Get("state")
	cookie, cookieErr := request.Cookie(consentCookie)
	if cookieErr != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
		s.consentFailed(writer, request, "the reply from Google does not match a reconnect started in this browser")
		return
	}
	if googleError := query.Get("error"); googleError != "" {
		s.gmailConsent.Discard(state)
		s.consentFailed(writer, request, fmt.Sprintf("Google did not grant access (%.60s)", googleError))
		return
	}
	refreshToken, err := s.gmailConsent.Complete(request.Context(), state, query.Get("code"))
	if err != nil {
		s.consentFailed(writer, request, err.Error())
		return
	}
	now := time.Now()
	if err := s.store.SaveGmailGrant(request.Context(), model.GmailGrant{
		ClientID:     s.gmailConsent.ClientID,
		RefreshToken: refreshToken,
		ConnectedAt:  now,
	}); err != nil {
		s.consentFailed(writer, request, err.Error())
		return
	}
	s.pollMu.Lock()
	// Staleness counts from the new grant, and the old grant's error no
	// longer describes the connection.
	s.poll.startedAt = now
	s.poll.lastError = ""
	s.pollMu.Unlock()
	s.wakeMailPoller()
	s.logger.Printf("Gmail connected through the dashboard")
	http.Redirect(writer, request, "/?gmail=connected", http.StatusSeeOther)
}

func (s *Server) consentFailed(writer http.ResponseWriter, request *http.Request, reason string) {
	s.logger.Printf("Gmail consent failed: %s", reason)
	http.Redirect(writer, request, "/?"+url.Values{"gmail": {"failed"}, "reason": {reason}}.Encode(), http.StatusSeeOther)
}

// consentCookie is scoped to the callback and sent along on Google's
// top-level redirect back, which SameSite=Lax allows.
func (s *Server) consentCookie(value string, maxAge int) *http.Cookie {
	cookie := &http.Cookie{
		Name:     consentCookie,
		Value:    value,
		Path:     gmail.CallbackPath,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	if redirect, err := url.Parse(s.gmailConsent.RedirectURI); err == nil {
		cookie.Path = redirect.Path
		cookie.Secure = redirect.Scheme == "https"
	}
	return cookie
}
