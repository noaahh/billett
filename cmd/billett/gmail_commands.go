package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"billett/internal/gmail"
	"billett/internal/ingest"
	"billett/internal/mailpoll"
	"billett/internal/store"
)

const (
	defaultGmailInterval = 15 * time.Minute
	defaultGmailLookback = 30 * 24 * time.Hour
)

// gmailCredentials reads the OAuth client and refresh token. Each value can
// come from its variable or, for secret managers, from a file named by the
// same variable with a _FILE suffix.
func gmailCredentials() (gmail.Credentials, error) {
	var credentials gmail.Credentials
	var err error
	if credentials.ClientID, err = envOrFile("BILLETT_GMAIL_CLIENT_ID"); err != nil {
		return credentials, err
	}
	if credentials.ClientSecret, err = envOrFile("BILLETT_GMAIL_CLIENT_SECRET"); err != nil {
		return credentials, err
	}
	if credentials.RefreshToken, err = envOrFile("BILLETT_GMAIL_REFRESH_TOKEN"); err != nil {
		return credentials, err
	}
	if !credentials.Empty() && !credentials.Complete() {
		return credentials, fmt.Errorf("Gmail polling needs BILLETT_GMAIL_CLIENT_ID, BILLETT_GMAIL_CLIENT_SECRET and BILLETT_GMAIL_REFRESH_TOKEN together")
	}
	return credentials, nil
}

func envOrFile(name string) (string, error) {
	if value := os.Getenv(name); value != "" {
		return value, nil
	}
	path := os.Getenv(name + "_FILE")
	if path == "" {
		return "", nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s_FILE: %w", name, err)
	}
	return strings.TrimSpace(string(content)), nil
}

func envDuration(name string, fallback time.Duration) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 15m", name)
	}
	return duration, nil
}

// newGmailPoller returns nil when no Gmail credentials are configured.
func newGmailPoller(database *store.Store, ingester *ingest.Service) (*mailpoll.Poller, time.Duration, error) {
	credentials, err := gmailCredentials()
	if err != nil || credentials.Empty() {
		return nil, 0, err
	}
	interval, err := envDuration("BILLETT_GMAIL_INTERVAL", defaultGmailInterval)
	if err != nil {
		return nil, 0, err
	}
	lookback, err := envDuration("BILLETT_GMAIL_LOOKBACK", defaultGmailLookback)
	if err != nil {
		return nil, 0, err
	}
	return &mailpoll.Poller{
		Mailbox:  gmail.NewClient(credentials),
		Store:    database,
		Ingester: ingester,
		Source:   "gmail",
		Query:    envOr("BILLETT_GMAIL_QUERY", mailpoll.DefaultQuery),
		Lookback: lookback,
	}, interval, nil
}

func gmailAuth(arguments []string) error {
	flags := flag.NewFlagSet("gmail-auth", flag.ContinueOnError)
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	clientID, err := envOrFile("BILLETT_GMAIL_CLIENT_ID")
	if err != nil {
		return err
	}
	clientSecret, err := envOrFile("BILLETT_GMAIL_CLIENT_SECRET")
	if err != nil {
		return err
	}
	if clientID == "" || clientSecret == "" {
		return fmt.Errorf("set BILLETT_GMAIL_CLIENT_ID and BILLETT_GMAIL_CLIENT_SECRET to the Desktop app OAuth client")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	refreshToken, err := gmail.Authorization{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Prompt: func(consentURL string) {
			fmt.Fprintf(os.Stderr, "Open this URL in a browser signed in to the Gmail account, and allow read-only access:\n\n%s\n\nWaiting for the consent callback...\n", consentURL)
		},
	}.Run(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "Refresh token (store it as BILLETT_GMAIL_REFRESH_TOKEN):")
	fmt.Println(refreshToken)
	return nil
}

func fetchGmail(arguments []string) error {
	flags := flag.NewFlagSet("fetch-gmail", flag.ContinueOnError)
	databasePath := flags.String("db", envOr("BILLETT_DB", "./data/billett.sqlite"), "SQLite database path")
	rawArchiveDir := flags.String("raw-archive", os.Getenv("BILLETT_RAW_ARCHIVE_DIR"), "optional private raw email archive directory")
	since := flags.String("since", "", "import receipts received on or after this date (YYYY-MM-DD); default: the lookback window")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	database, err := store.Open(*databasePath)
	if err != nil {
		return err
	}
	defer database.Close()
	poller, _, err := newGmailPoller(database, &ingest.Service{Store: database, RawArchiveDir: *rawArchiveDir})
	if err != nil {
		return err
	}
	if poller == nil {
		return fmt.Errorf("Gmail is not configured: set BILLETT_GMAIL_CLIENT_ID, BILLETT_GMAIL_CLIENT_SECRET and BILLETT_GMAIL_REFRESH_TOKEN")
	}
	from := time.Now().Add(-poller.Lookback)
	if *since != "" {
		if from, err = time.Parse("2006-01-02", *since); err != nil {
			return fmt.Errorf("parse -since: %w", err)
		}
	}
	report, err := poller.PollSince(context.Background(), from)
	fmt.Printf("matched %d, new %d, imported %d message(s) with %d journey(s), %d need review\n",
		report.Matched, report.New, report.Imported, report.Journeys, report.Rejected)
	return err
}
