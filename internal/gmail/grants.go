package gmail

import (
	"context"
	"errors"
	"fmt"
	"time"

	"billett/internal/model"
)

// ErrNotConnected means no refresh token is available yet: the dashboard
// stored none and BILLETT_GMAIL_REFRESH_TOKEN is not set.
var ErrNotConnected = errors.New("Gmail is not connected: connect it from the dashboard or set BILLETT_GMAIL_REFRESH_TOKEN")

// Where a grant came from.
const (
	SourceDashboard   = "dashboard"
	SourceEnvironment = "environment"
)

// OAuthClient is an OAuth client ID and its secret.
type OAuthClient struct {
	ID     string
	Secret string
}

func (c OAuthClient) Complete() bool {
	return c.ID != "" && c.Secret != ""
}

// GrantStore reads the grant the dashboard's consent flow stored.
type GrantStore interface {
	GmailGrant(ctx context.Context) (model.GmailGrant, bool, error)
}

// Grant is the refresh token polling uses, with the client to refresh it.
type Grant struct {
	Credentials Credentials
	Source      string
	// ConnectedAt is when the dashboard stored the grant; zero for a token
	// from the environment.
	ConnectedAt time.Time
}

// Grants decides which refresh token polling uses. A grant stored by the
// dashboard wins over the environment's, so a reconnect takes effect without
// touching the deployment. The environment's token stays the bootstrap and
// the fallback, which keeps deployments from before the dashboard flow
// working unchanged.
type Grants struct {
	// Web is the Web application client of the dashboard's consent flow.
	Web OAuthClient
	// Bootstrap is the Desktop client and refresh token from
	// BILLETT_GMAIL_CLIENT_ID, _SECRET and _REFRESH_TOKEN.
	Bootstrap Credentials
	Store     GrantStore
}

func (g Grants) Current(ctx context.Context) (Grant, error) {
	var orphan model.GmailGrant
	if g.Store != nil {
		stored, found, err := g.Store.GmailGrant(ctx)
		if err != nil {
			return Grant{}, err
		}
		if found {
			if client, ok := g.clientFor(stored.ClientID); ok {
				return Grant{
					Credentials: Credentials{ClientID: client.ID, ClientSecret: client.Secret, RefreshToken: stored.RefreshToken},
					Source:      SourceDashboard,
					ConnectedAt: stored.ConnectedAt,
				}, nil
			}
			// Google refreshes a token only with the client that issued it,
			// so a grant from a client no longer configured is useless.
			orphan = stored
		}
	}
	if g.Bootstrap.Complete() {
		return Grant{Credentials: g.Bootstrap, Source: SourceEnvironment}, nil
	}
	if orphan.ClientID != "" {
		return Grant{}, fmt.Errorf("the stored Gmail grant belongs to OAuth client %s, which is no longer configured; reconnect Gmail", orphan.ClientID)
	}
	return Grant{}, ErrNotConnected
}

// Credentials returns what the Gmail client refreshes its access token with.
func (g Grants) Credentials(ctx context.Context) (Credentials, error) {
	grant, err := g.Current(ctx)
	return grant.Credentials, err
}

func (g Grants) clientFor(id string) (OAuthClient, bool) {
	switch {
	case id == "":
		return OAuthClient{}, false
	case g.Web.Complete() && id == g.Web.ID:
		return g.Web, true
	case g.Bootstrap.ClientID != "" && g.Bootstrap.ClientSecret != "" && id == g.Bootstrap.ClientID:
		return OAuthClient{ID: g.Bootstrap.ClientID, Secret: g.Bootstrap.ClientSecret}, true
	}
	return OAuthClient{}, false
}
