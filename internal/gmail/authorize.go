package gmail

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

const DefaultAuthURL = "https://accounts.google.com/o/oauth2/v2/auth"

// Authorization runs Google's OAuth flow for installed apps once, to obtain
// a refresh token: a loopback redirect on a random local port, PKCE, and
// offline access so Google issues a refresh token at all.
type Authorization struct {
	ClientID     string
	ClientSecret string
	AuthURL      string
	TokenURL     string
	HTTPClient   *http.Client
	// Prompt receives the consent URL the person has to open.
	Prompt func(consentURL string)
}

func (a Authorization) Run(ctx context.Context) (string, error) {
	if a.ClientID == "" || a.ClientSecret == "" {
		return "", fmt.Errorf("an OAuth client ID and secret are required")
	}
	if a.AuthURL == "" {
		a.AuthURL = DefaultAuthURL
	}
	if a.TokenURL == "" {
		a.TokenURL = DefaultTokenURL
	}
	if a.HTTPClient == nil {
		a.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("open loopback listener: %w", err)
	}
	redirectURI := "http://" + listener.Addr().String() + "/"
	state := randomToken()
	verifier := randomToken()
	consentURL, err := buildConsentURL(a.AuthURL, a.ClientID, redirectURI, state, verifier)
	if err != nil {
		listener.Close()
		return "", err
	}

	type callback struct {
		code string
		err  error
	}
	results := make(chan callback, 1)
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			query := request.URL.Query()
			var result callback
			switch {
			case query.Get("state") != state:
				result.err = fmt.Errorf("consent callback has the wrong state")
			case query.Get("error") != "":
				result.err = fmt.Errorf("consent was not granted: %s", query.Get("error"))
			case query.Get("code") == "":
				result.err = fmt.Errorf("consent callback has no code")
			default:
				result.code = query.Get("code")
			}
			if result.err != nil {
				http.Error(writer, result.err.Error(), http.StatusBadRequest)
			} else {
				fmt.Fprintln(writer, "billett has its Gmail access. You can close this tab.")
			}
			select {
			case results <- result:
			default:
			}
		}),
	}
	go server.Serve(listener)
	defer server.Close()

	if a.Prompt != nil {
		a.Prompt(consentURL)
	}

	var result callback
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case result = <-results:
	}
	if result.err != nil {
		return "", result.err
	}

	refreshToken, err := exchangeCode(ctx, a.HTTPClient, a.TokenURL, a.ClientID, a.ClientSecret, result.code, verifier, redirectURI)
	if errors.Is(err, errNoRefreshToken) {
		return "", errors.New("Google returned no refresh token; remove billett under Third-party access in the Google account and run gmail-auth again")
	}
	return refreshToken, err
}

// buildConsentURL asks Google for offline access with a fresh consent, so it
// returns a refresh token every time, bound to the PKCE verifier.
func buildConsentURL(authURL, clientID, redirectURI, state, verifier string) (string, error) {
	consent, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	challenge := sha256.Sum256([]byte(verifier))
	consent.RawQuery = url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"scope":                 {Scope},
		"access_type":           {"offline"},
		"prompt":                {"consent"},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}.Encode()
	return consent.String(), nil
}

var errNoRefreshToken = errors.New("Google returned no refresh token")

// exchangeCode trades the consent callback's code for a refresh token.
func exchangeCode(ctx context.Context, client *http.Client, tokenURL, clientID, clientSecret, code, verifier, redirectURI string) (string, error) {
	token, err := requestToken(ctx, client, tokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
	})
	if err != nil {
		return "", fmt.Errorf("exchange consent code: %w", err)
	}
	if token.RefreshToken == "" {
		return "", errNoRefreshToken
	}
	return token.RefreshToken, nil
}

func randomToken() string {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(buffer)
}
