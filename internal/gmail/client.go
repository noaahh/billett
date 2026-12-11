// Package gmail reads messages from a Gmail mailbox through the Gmail API
// with the read-only scope. It talks to the two endpoints it needs over
// plain HTTP instead of pulling in the Google API client libraries.
package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Scope grants read access to messages and settings, nothing else: the
// poller can never send, label, archive or delete mail.
const Scope = "https://www.googleapis.com/auth/gmail.readonly"

const (
	DefaultTokenURL = "https://oauth2.googleapis.com/token"
	DefaultAPIURL   = "https://gmail.googleapis.com/gmail/v1/users/me"
	maxRawBytes     = 25 << 20
)

// Credentials identify an OAuth client and a refresh token it issued: the
// Desktop app client and the token `billett gmail-auth` printed, or the Web
// application client and the token the dashboard's consent flow stored.
type Credentials struct {
	ClientID     string
	ClientSecret string
	RefreshToken string
}

func (c Credentials) Complete() bool {
	return c.ClientID != "" && c.ClientSecret != "" && c.RefreshToken != ""
}

func (c Credentials) Empty() bool {
	return c.ClientID == "" && c.ClientSecret == "" && c.RefreshToken == ""
}

// CredentialSource supplies the credentials at the time of each call, so a
// refresh token replaced while the server runs takes effect on the next one.
type CredentialSource interface {
	Credentials(ctx context.Context) (Credentials, error)
}

type staticCredentials Credentials

func (c staticCredentials) Credentials(context.Context) (Credentials, error) {
	return Credentials(c), nil
}

type Client struct {
	Source     CredentialSource
	HTTPClient *http.Client
	TokenURL   string
	APIURL     string

	mu          sync.Mutex
	accessToken string
	expiresAt   time.Time
	// issuedFor is the grant the cached access token came from; another
	// grant drops the cache.
	issuedFor Credentials
}

func NewClient(credentials Credentials) *Client {
	return NewClientFrom(staticCredentials(credentials))
}

func NewClientFrom(source CredentialSource) *Client {
	return &Client{
		Source:     source,
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
		TokenURL:   DefaultTokenURL,
		APIURL:     DefaultAPIURL,
	}
}

// List returns the IDs of every message matching a Gmail search query,
// newest first, across all result pages. Spam and trash are excluded.
func (c *Client) List(ctx context.Context, query string) ([]string, error) {
	ids := make([]string, 0)
	pageToken := ""
	for {
		values := url.Values{"q": {query}, "maxResults": {"500"}}
		if pageToken != "" {
			values.Set("pageToken", pageToken)
		}
		var page struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := c.get(ctx, "/messages?"+values.Encode(), &page); err != nil {
			return nil, fmt.Errorf("list Gmail messages: %w", err)
		}
		for _, message := range page.Messages {
			ids = append(ids, message.ID)
		}
		if page.NextPageToken == "" {
			return ids, nil
		}
		pageToken = page.NextPageToken
	}
}

// Raw returns the complete RFC 5322 message, as the Gmail web interface's
// "Download message" would.
func (c *Client) Raw(ctx context.Context, id string) ([]byte, error) {
	var message struct {
		Raw string `json:"raw"`
	}
	if err := c.get(ctx, "/messages/"+url.PathEscape(id)+"?format=raw", &message); err != nil {
		return nil, fmt.Errorf("fetch Gmail message %s: %w", id, err)
	}
	raw, err := base64.URLEncoding.DecodeString(message.Raw)
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(message.Raw)
	}
	if err != nil {
		return nil, fmt.Errorf("decode Gmail message %s: %w", id, err)
	}
	return raw, nil
}

func (c *Client) get(ctx context.Context, path string, into any) error {
	token, err := c.token(ctx)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIURL+path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := c.HTTPClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxRawBytes*2))
	if err != nil {
		return err
	}
	if response.StatusCode == http.StatusUnauthorized {
		// Drop the cached token so the next call refreshes it.
		c.mu.Lock()
		c.accessToken = ""
		c.mu.Unlock()
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Gmail API returned %s: %s", response.Status, apiErrorMessage(body))
	}
	return json.Unmarshal(body, into)
}

func (c *Client) token(ctx context.Context) (string, error) {
	credentials, err := c.Source.Credentials(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accessToken != "" && c.issuedFor == credentials && time.Now().Before(c.expiresAt) {
		return c.accessToken, nil
	}
	c.accessToken = ""
	result, err := requestToken(ctx, c.HTTPClient, c.TokenURL, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {credentials.ClientID},
		"client_secret": {credentials.ClientSecret},
		"refresh_token": {credentials.RefreshToken},
	})
	if err != nil {
		return "", fmt.Errorf("refresh Gmail access token: %w", err)
	}
	c.issuedFor = credentials
	c.accessToken = result.AccessToken
	// Refresh a minute early so a token never expires mid-request.
	c.expiresAt = time.Now().Add(time.Duration(result.ExpiresIn)*time.Second - time.Minute)
	return c.accessToken, nil
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

func requestToken(ctx context.Context, client *http.Client, tokenURL string, values url.Values) (tokenResponse, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(values.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		return tokenResponse{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return tokenResponse{}, err
	}
	if response.StatusCode != http.StatusOK {
		// invalid_grant here means the refresh token was revoked or expired:
		// reconnect Gmail from the dashboard or run `billett gmail-auth` again.
		return tokenResponse{}, fmt.Errorf("token endpoint returned %s: %s", response.Status, apiErrorMessage(body))
	}
	var result tokenResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return tokenResponse{}, fmt.Errorf("decode token response: %w", err)
	}
	if result.AccessToken == "" {
		return tokenResponse{}, fmt.Errorf("token response has no access token")
	}
	return result, nil
}

// apiErrorMessage extracts the error text from either a Gmail API error or
// an OAuth token endpoint error, without echoing anything else.
func apiErrorMessage(body []byte) string {
	var payload struct {
		Error            json.RawMessage `json:"error"`
		ErrorDescription string          `json:"error_description"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "unreadable error response"
	}
	var code string
	if err := json.Unmarshal(payload.Error, &code); err == nil {
		if payload.ErrorDescription != "" {
			return code + ": " + payload.ErrorDescription
		}
		return code
	}
	var apiError struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(payload.Error, &apiError); err == nil && apiError.Message != "" {
		return apiError.Message
	}
	return "no error detail"
}
