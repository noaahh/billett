package model

import "time"

// GmailGrant is a Gmail refresh token the dashboard's consent flow stored.
// Google refreshes a token only for the OAuth client that issued it, so the
// grant keeps that client's ID. The token never leaves the server: it has no
// JSON name.
type GmailGrant struct {
	ClientID     string    `json:"clientId"`
	RefreshToken string    `json:"-"`
	ConnectedAt  time.Time `json:"connectedAt"`
}
