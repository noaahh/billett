package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"billett/internal/ingest"
	"billett/internal/store"
)

func TestGmailPollingConfiguration(t *testing.T) {
	directory := t.TempDir()
	database, err := store.Open(filepath.Join(directory, "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretFile := filepath.Join(directory, "web-secret")
	if err := os.WriteFile(secretFile, []byte("web-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	variables := []string{
		"BILLETT_GMAIL_CLIENT_ID", "BILLETT_GMAIL_CLIENT_SECRET", "BILLETT_GMAIL_REFRESH_TOKEN",
		"BILLETT_GMAIL_WEB_CLIENT_ID", "BILLETT_GMAIL_WEB_CLIENT_SECRET", "BILLETT_GMAIL_WEB_CLIENT_SECRET_FILE",
		"BILLETT_PUBLIC_URL",
	}
	tests := []struct {
		name        string
		env         map[string]string
		wantErr     string
		wantPolling bool
		wantURI     string
	}{
		{name: "nothing configured"},
		{
			name:        "environment grant only, as before",
			env:         map[string]string{"BILLETT_GMAIL_CLIENT_ID": "d", "BILLETT_GMAIL_CLIENT_SECRET": "s", "BILLETT_GMAIL_REFRESH_TOKEN": "t"},
			wantPolling: true,
		},
		{
			name:    "partial environment grant",
			env:     map[string]string{"BILLETT_GMAIL_CLIENT_ID": "d", "BILLETT_GMAIL_CLIENT_SECRET": "s"},
			wantErr: "together",
		},
		{
			name: "web client from a file and a public URL",
			env: map[string]string{"BILLETT_GMAIL_WEB_CLIENT_ID": "web-id", "BILLETT_GMAIL_WEB_CLIENT_SECRET_FILE": secretFile,
				"BILLETT_PUBLIC_URL": "https://billett.lionmountain.me/"},
			wantPolling: true,
			wantURI:     "https://billett.lionmountain.me/api/gmail/callback",
		},
		{
			name:    "web client without a public URL",
			env:     map[string]string{"BILLETT_GMAIL_WEB_CLIENT_ID": "web-id", "BILLETT_GMAIL_WEB_CLIENT_SECRET": "web-secret"},
			wantErr: "BILLETT_PUBLIC_URL",
		},
		{
			name:    "web client ID without its secret",
			env:     map[string]string{"BILLETT_GMAIL_WEB_CLIENT_ID": "web-id", "BILLETT_PUBLIC_URL": "https://billett.lionmountain.me"},
			wantErr: "together",
		},
		{
			name: "public URL without a scheme",
			env: map[string]string{"BILLETT_GMAIL_WEB_CLIENT_ID": "web-id", "BILLETT_GMAIL_WEB_CLIENT_SECRET": "web-secret",
				"BILLETT_PUBLIC_URL": "billett.lionmountain.me"},
			wantErr: "absolute",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, name := range variables {
				t.Setenv(name, test.env[name])
			}
			polling, err := newGmailPolling(database, &ingest.Service{Store: database})
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("err = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (polling != nil) != test.wantPolling {
				t.Fatalf("polling = %v, want %v", polling != nil, test.wantPolling)
			}
			if test.wantURI != "" {
				if polling.consent == nil || polling.consent.RedirectURI != test.wantURI || polling.consent.ClientSecret != "web-secret" {
					t.Fatalf("consent = %+v", polling.consent)
				}
				if polling.grants.Web.ID != "web-id" {
					t.Fatalf("grants web client = %q", polling.grants.Web.ID)
				}
			} else if polling != nil && polling.consent != nil {
				t.Fatal("a consent flow without a Web client")
			}
		})
	}
}

func TestFetchGmailReparseNeedsSince(t *testing.T) {
	err := fetchGmail([]string{"-db", filepath.Join(t.TempDir(), "billett.sqlite"), "--reparse"})
	if err == nil || !strings.Contains(err.Error(), "--since") {
		t.Fatalf("got %v, want --reparse refused without --since", err)
	}
}
