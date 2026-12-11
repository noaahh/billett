package mailpoll

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"billett/internal/ingest"
	"billett/internal/model"
	"billett/internal/store"
)

type fakeMailbox struct {
	messages map[string][]byte
	order    []string
	queries  []string
	fetched  []string
	failRaw  string
}

func (m *fakeMailbox) List(_ context.Context, query string) ([]string, error) {
	m.queries = append(m.queries, query)
	return append([]string(nil), m.order...), nil
}

func (m *fakeMailbox) Raw(_ context.Context, id string) ([]byte, error) {
	if id == m.failRaw {
		return nil, errors.New("connection reset")
	}
	m.fetched = append(m.fetched, id)
	return m.messages[id], nil
}

func newPoller(t *testing.T, mailbox *fakeMailbox) (*Poller, *store.Store) {
	t.Helper()
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return &Poller{
		Mailbox:  mailbox,
		Store:    database,
		Ingester: &ingest.Service{Store: database},
		Source:   "gmail",
		Lookback: 24 * time.Hour,
	}, database
}

func testEmail(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "emailparse", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPollImportsEachMessageOnce(t *testing.T) {
	mailbox := &fakeMailbox{
		// Newest first, as Gmail lists them.
		order: []string{"newsletter", "easyride"},
		messages: map[string][]byte{
			"easyride":   testEmail(t, "easyride.eml"),
			"newsletter": []byte("Subject: Neue Angebote\r\n\r\nnot a receipt"),
		},
	}
	poller, database := newPoller(t, mailbox)

	report, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Matched != 2 || report.New != 2 || report.Imported != 1 || report.Journeys != 1 || report.Rejected != 1 {
		t.Fatalf("first report = %+v", report)
	}
	if strings.Join(mailbox.fetched, ",") != "easyride,newsletter" {
		t.Fatalf("fetched %v, want oldest first", mailbox.fetched)
	}
	if !strings.Contains(mailbox.queries[0], DefaultQuery+" after:") {
		t.Fatalf("query = %q", mailbox.queries[0])
	}

	report, err = poller.Poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Matched != 2 || report.New != 0 || len(mailbox.fetched) != 2 {
		t.Fatalf("second pass re-fetched: report %+v, fetched %v", report, mailbox.fetched)
	}

	summary, err := database.IngestionSummary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The imported message must keep its status rather than turn into a
	// duplicate on the next pass.
	if summary.Imported != 1 || summary.Duplicates != 0 || summary.Rejected != 1 {
		t.Fatalf("ingestion summary = %+v", summary)
	}
}

func TestPollRetriesMessagesItCouldNotFetch(t *testing.T) {
	mailbox := &fakeMailbox{
		order:    []string{"easyride"},
		messages: map[string][]byte{"easyride": testEmail(t, "easyride.eml")},
		failRaw:  "easyride",
	}
	poller, _ := newPoller(t, mailbox)
	if _, err := poller.Poll(context.Background()); err == nil {
		t.Fatal("expected the fetch error")
	}
	mailbox.failRaw = ""
	report, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.New != 1 || report.Journeys != 1 {
		t.Fatalf("retry report = %+v", report)
	}
}

func TestReparseFetchesHandledMessagesAgainAndKeepsConfirmations(t *testing.T) {
	ctx := context.Background()
	mailbox := &fakeMailbox{
		order: []string{"newsletter", "purchase"},
		messages: map[string][]byte{
			"purchase":   testEmail(t, "online_purchase.eml"),
			"newsletter": []byte("Subject: Neue Angebote\r\n\r\nnot a receipt"),
		},
	}
	poller, database := newPoller(t, mailbox)
	if _, err := poller.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	journeys, err := database.ListJourneys(ctx)
	if err != nil || len(journeys) != 1 {
		t.Fatalf("journeys after import: %d, err %v", len(journeys), err)
	}
	confirmed, notes := "confirmed", "Rode it"
	if _, err := database.PatchJourney(ctx, journeys[0].ID, model.JourneyPatch{OccurrenceStatus: &confirmed, Notes: &notes}); err != nil {
		t.Fatal(err)
	}

	report, err := poller.ReparseSince(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if report.Matched != 2 || report.New != 0 || report.Reparsed != 1 || report.Journeys != 0 || report.Rejected != 1 {
		t.Fatalf("reparse report = %+v", report)
	}
	if strings.Join(mailbox.fetched, ",") != "purchase,newsletter,purchase,newsletter" {
		t.Fatalf("fetched %v, want every message fetched again", mailbox.fetched)
	}
	after, err := database.ListJourneys(ctx)
	if err != nil || len(after) != 1 {
		t.Fatalf("journeys after reparse: %d, err %v", len(after), err)
	}
	if after[0].ID != journeys[0].ID || after[0].OccurrenceStatus != "confirmed" || after[0].Notes != notes {
		t.Fatalf("journey after reparse: %+v", after[0])
	}
	summary, err := database.IngestionSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Total != 2 || summary.Imported != 1 || summary.Journeys != 1 {
		t.Fatalf("ingestion summary after reparse = %+v", summary)
	}
}
