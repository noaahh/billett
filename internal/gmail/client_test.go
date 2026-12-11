package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func fakeGoogle(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var refreshes atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(writer http.ResponseWriter, request *http.Request) {
		if err := request.ParseForm(); err != nil {
			t.Error(err)
		}
		switch request.Form.Get("grant_type") {
		case "refresh_token":
			// refresh-2 stands for a grant obtained by a later reconnect.
			access := map[string]string{"refresh-1": "access-1", "refresh-2": "access-2"}[request.Form.Get("refresh_token")]
			if access == "" {
				writer.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_grant", "error_description": "Token has been expired or revoked."})
				return
			}
			refreshes.Add(1)
			json.NewEncoder(writer).Encode(map[string]any{"access_token": access, "expires_in": 3599})
		case "authorization_code":
			if request.Form.Get("code") != "code-1" || request.Form.Get("code_verifier") == "" {
				writer.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			json.NewEncoder(writer).Encode(map[string]any{"access_token": "access-1", "refresh_token": "refresh-1", "expires_in": 3599})
		}
	})
	mux.HandleFunc("GET /api/messages", func(writer http.ResponseWriter, request *http.Request) {
		if authorization := request.Header.Get("Authorization"); authorization != "Bearer access-1" && authorization != "Bearer access-2" {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		if request.URL.Query().Get("q") != "from:sbb.ch" {
			t.Errorf("query = %q", request.URL.Query().Get("q"))
		}
		if request.URL.Query().Get("pageToken") == "" {
			json.NewEncoder(writer).Encode(map[string]any{
				"messages":      []map[string]string{{"id": "m2"}, {"id": "m1"}},
				"nextPageToken": "page-2",
			})
			return
		}
		json.NewEncoder(writer).Encode(map[string]any{"messages": []map[string]string{{"id": "m0"}}})
	})
	mux.HandleFunc("GET /api/messages/{id}", func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("format") != "raw" {
			t.Errorf("format = %q", request.URL.Query().Get("format"))
		}
		raw := "Subject: EasyRide Kaufquittung\r\n\r\nbody of " + request.PathValue("id")
		json.NewEncoder(writer).Encode(map[string]string{"raw": base64.URLEncoding.EncodeToString([]byte(raw))})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, &refreshes
}

func testClient(server *httptest.Server, refreshToken string) *Client {
	client := NewClient(Credentials{ClientID: "id", ClientSecret: "secret", RefreshToken: refreshToken})
	client.TokenURL = server.URL + "/token"
	client.APIURL = server.URL + "/api"
	return client
}

func TestClientListsAllPagesAndReusesToken(t *testing.T) {
	server, refreshes := fakeGoogle(t)
	client := testClient(server, "refresh-1")
	ids, err := client.List(context.Background(), "from:sbb.ch")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "m2,m1,m0" {
		t.Fatalf("ids = %v", ids)
	}
	raw, err := client.Raw(context.Background(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "body of m1") {
		t.Fatalf("raw = %q", raw)
	}
	if refreshes.Load() != 1 {
		t.Fatalf("refreshed %d times, want 1", refreshes.Load())
	}
}

func TestClientReportsRevokedGrant(t *testing.T) {
	server, _ := fakeGoogle(t)
	_, err := testClient(server, "revoked").List(context.Background(), "from:sbb.ch")
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("err = %v, want invalid_grant", err)
	}
}

func TestAuthorizationReturnsRefreshToken(t *testing.T) {
	server, _ := fakeGoogle(t)
	token, err := Authorization{
		ClientID:     "id",
		ClientSecret: "secret",
		AuthURL:      server.URL + "/auth",
		TokenURL:     server.URL + "/token",
		Prompt: func(consentURL string) {
			parsed, err := url.Parse(consentURL)
			if err != nil {
				t.Error(err)
				return
			}
			query := parsed.Query()
			if query.Get("scope") != Scope || query.Get("access_type") != "offline" || query.Get("code_challenge_method") != "S256" {
				t.Errorf("consent query = %v", query)
			}
			// Stands in for the browser following Google's redirect.
			go func() {
				response, err := http.Get(query.Get("redirect_uri") + "?state=" + url.QueryEscape(query.Get("state")) + "&code=code-1")
				if err != nil {
					t.Error(err)
					return
				}
				response.Body.Close()
			}()
		},
	}.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if token != "refresh-1" {
		t.Fatalf("token = %q", token)
	}
}

// swappableSource stands in for the grant resolver while the dashboard
// stores a new grant.
type swappableSource struct {
	mu          sync.Mutex
	credentials Credentials
}

func (s *swappableSource) Credentials(context.Context) (Credentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.credentials, nil
}

func (s *swappableSource) set(refreshToken string) {
	s.mu.Lock()
	s.credentials.RefreshToken = refreshToken
	s.mu.Unlock()
}

func TestClientPicksUpReplacedGrantWithoutRestart(t *testing.T) {
	server, refreshes := fakeGoogle(t)
	source := &swappableSource{credentials: Credentials{ClientID: "web-id", ClientSecret: "web-secret", RefreshToken: "revoked"}}
	client := NewClientFrom(source)
	client.TokenURL = server.URL + "/token"
	client.APIURL = server.URL + "/api"

	if _, err := client.List(context.Background(), "from:sbb.ch"); err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("revoked grant: err = %v, want invalid_grant", err)
	}
	source.set("refresh-1")
	if _, err := client.List(context.Background(), "from:sbb.ch"); err != nil {
		t.Fatalf("after reconnect: %v", err)
	}
	if refreshes.Load() != 1 {
		t.Fatalf("refreshed %d times, want 1", refreshes.Load())
	}
	// A second reconnect must not keep using the access token of the first.
	source.set("refresh-2")
	if _, err := client.List(context.Background(), "from:sbb.ch"); err != nil {
		t.Fatalf("after second reconnect: %v", err)
	}
	if refreshes.Load() != 2 {
		t.Fatalf("refreshed %d times, want 2: the cached token outlived its grant", refreshes.Load())
	}
}

func TestClientReportsNotConnected(t *testing.T) {
	client := NewClientFrom(Grants{})
	if _, err := client.List(context.Background(), "from:sbb.ch"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected", err)
	}
}
