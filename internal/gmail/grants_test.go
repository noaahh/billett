package gmail

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"billett/internal/model"
)

type fakeGrantStore struct {
	grant model.GmailGrant
	found bool
	err   error
}

func (s fakeGrantStore) GmailGrant(context.Context) (model.GmailGrant, bool, error) {
	return s.grant, s.found, s.err
}

func TestGrantsPrecedence(t *testing.T) {
	connectedAt := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	web := OAuthClient{ID: "web-id", Secret: "web-secret"}
	desktop := Credentials{ClientID: "desktop-id", ClientSecret: "desktop-secret", RefreshToken: "env-token"}
	stored := fakeGrantStore{found: true, grant: model.GmailGrant{ClientID: "web-id", RefreshToken: "db-token", ConnectedAt: connectedAt}}

	tests := []struct {
		name       string
		grants     Grants
		want       Credentials
		wantSource string
		wantErr    string
	}{
		{
			name:       "stored grant wins over the environment",
			grants:     Grants{Web: web, Bootstrap: desktop, Store: stored},
			want:       Credentials{ClientID: "web-id", ClientSecret: "web-secret", RefreshToken: "db-token"},
			wantSource: SourceDashboard,
		},
		{
			name:       "environment without a stored grant",
			grants:     Grants{Web: web, Bootstrap: desktop, Store: fakeGrantStore{}},
			want:       desktop,
			wantSource: SourceEnvironment,
		},
		{
			name:       "environment only, as before the dashboard flow",
			grants:     Grants{Bootstrap: desktop},
			want:       desktop,
			wantSource: SourceEnvironment,
		},
		{
			name:    "nothing to poll with",
			grants:  Grants{Web: web, Store: fakeGrantStore{}},
			wantErr: ErrNotConnected.Error(),
		},
		{
			name: "stored grant of the desktop client refreshes with the desktop secret",
			grants: Grants{Bootstrap: Credentials{ClientID: "desktop-id", ClientSecret: "desktop-secret"},
				Store: fakeGrantStore{found: true, grant: model.GmailGrant{ClientID: "desktop-id", RefreshToken: "db-token"}}},
			want:       Credentials{ClientID: "desktop-id", ClientSecret: "desktop-secret", RefreshToken: "db-token"},
			wantSource: SourceDashboard,
		},
		{
			name: "stored grant of a client no longer configured falls back to the environment",
			grants: Grants{Web: OAuthClient{ID: "new-web-id", Secret: "s"}, Bootstrap: desktop,
				Store: stored},
			want:       desktop,
			wantSource: SourceEnvironment,
		},
		{
			name:    "stored grant of a client no longer configured, no fallback",
			grants:  Grants{Web: OAuthClient{ID: "new-web-id", Secret: "s"}, Store: stored},
			wantErr: "belongs to OAuth client web-id",
		},
		{
			name:    "store errors are not hidden by the fallback",
			grants:  Grants{Bootstrap: desktop, Store: fakeGrantStore{err: errors.New("disk I/O error")}},
			wantErr: "disk I/O error",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			grant, err := test.grants.Current(context.Background())
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("err = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if grant.Credentials != test.want || grant.Source != test.wantSource {
				t.Fatalf("got %+v from %s, want %+v from %s", grant.Credentials, grant.Source, test.want, test.wantSource)
			}
			if test.wantSource == SourceDashboard && test.grants.Store.(fakeGrantStore).grant.ConnectedAt != grant.ConnectedAt {
				t.Fatalf("connectedAt = %v", grant.ConnectedAt)
			}
		})
	}
}

func TestNotConnectedIsDistinguishable(t *testing.T) {
	_, err := Grants{}.Current(context.Background())
	if !errors.Is(err, ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected", err)
	}
}
