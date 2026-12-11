package httpapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"billett/internal/ingest"
	"billett/internal/mailpoll"
	"billett/internal/model"
	"billett/internal/routes"
	"billett/internal/store"
)

func TestUploadListsJourneyAndDeduplicates(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	app, err := New(database, routes.NewMatcher(""), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()
	raw, err := os.ReadFile(filepath.Join("..", "emailparse", "testdata", "easyride.eml"))
	if err != nil {
		t.Fatal(err)
	}

	first := uploadEmail(t, handler, raw)
	if first.Code != http.StatusCreated {
		t.Fatalf("first upload: got %d, want %d: %s", first.Code, http.StatusCreated, first.Body.String())
	}
	second := uploadEmail(t, handler, raw)
	if second.Code != http.StatusOK {
		t.Fatalf("duplicate upload: got %d, want %d: %s", second.Code, http.StatusOK, second.Body.String())
	}
	var duplicate struct {
		Created bool `json:"created"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &duplicate); err != nil {
		t.Fatal(err)
	}
	if duplicate.Created {
		t.Fatal("duplicate upload was reported as created")
	}

	request := httptest.NewRequest(http.MethodGet, "/api/journeys", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("list journeys: got %d: %s", response.Code, response.Body.String())
	}
	var listed struct {
		Journeys []struct {
			Origin      string `json:"originName"`
			Destination string `json:"destinationName"`
			PriceCents  int64  `json:"priceCents"`
		} `json:"journeys"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Journeys) != 1 {
		t.Fatalf("journey count: got %d, want 1", len(listed.Journeys))
	}
	journey := listed.Journeys[0]
	if journey.Origin != "Zürich HB" || journey.Destination != "Bern" || journey.PriceCents != 2550 {
		t.Fatalf("unexpected journey: %+v", journey)
	}
}

func TestUploadStoresEveryOnlinePurchaseTicket(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	app, err := New(database, routes.NewMatcher(""), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "emailparse", "testdata", "online_purchase.eml"))
	if err != nil {
		t.Fatal(err)
	}
	secondTicket := strings.Join([]string{
		"++ Abschnitt 3: Billett 2",
		"Example Passenger",
		"01.01.1990",
		"Streckenbillett",
		"Interlaken Ost",
		"Bern",
		"2. Klasse, einfache Fahrt, Halbtax-Abo",
		"CHF 15.00",
		"Gültig:",
		"03.08.2026 00:00 -",
		"04.08.2026 05:00",
		"[Ende Abschnitt 3]",
		"++ Abschnitt 4:",
	}, "\n")
	raw = []byte(strings.Replace(string(raw), "++ Abschnitt 3:\n", secondTicket+"\n", 1))

	response := uploadEmail(t, app.Handler(), raw)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload: got %d, want %d: %s", response.Code, http.StatusCreated, response.Body.String())
	}
	var imported struct {
		CreatedCount int             `json:"createdCount"`
		Journeys     []model.Journey `json:"journeys"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &imported); err != nil {
		t.Fatal(err)
	}
	if imported.CreatedCount != 2 || len(imported.Journeys) != 2 {
		t.Fatalf("imported tickets: got %d created and %d returned, want 2", imported.CreatedCount, len(imported.Journeys))
	}

	duplicate := uploadEmail(t, app.Handler(), raw)
	if duplicate.Code != http.StatusOK {
		t.Fatalf("duplicate: got %d, want %d: %s", duplicate.Code, http.StatusOK, duplicate.Body.String())
	}
}

func TestImportReturnsWhileRouteMatchesInBackground(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	matcher := &blockingRouteMatcher{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	app, err := New(database, matcher, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	workerContext, stopWorker := context.WithCancel(context.Background())
	defer stopWorker()
	if err := app.Start(workerContext); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "emailparse", "testdata", "easyride.eml"))
	if err != nil {
		t.Fatal(err)
	}

	response := uploadEmail(t, app.Handler(), raw)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload: got %d, want %d: %s", response.Code, http.StatusCreated, response.Body.String())
	}
	var imported struct {
		Journey model.Journey `json:"journey"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &imported); err != nil {
		t.Fatal(err)
	}
	if imported.Journey.RouteStatus != "queued" && imported.Journey.RouteStatus != "matching" {
		t.Fatalf("imported route status: got %q, want queued or matching", imported.Journey.RouteStatus)
	}

	select {
	case <-matcher.started:
	case <-time.After(2 * time.Second):
		t.Fatal("background matcher did not start")
	}
	request := httptest.NewRequest(http.MethodGet, "/api/journeys", nil)
	listedResponse := httptest.NewRecorder()
	app.Handler().ServeHTTP(listedResponse, request)
	var listed struct {
		Journeys []model.Journey `json:"journeys"`
	}
	if err := json.Unmarshal(listedResponse.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Journeys) != 1 {
		t.Fatalf("listed journeys: got %d, want 1", len(listed.Journeys))
	}
	if listed.Journeys[0].RouteStatus != "matching" || listed.Journeys[0].RouteProgress != 55 {
		t.Fatalf("visible progress: got status %q at %d%%", listed.Journeys[0].RouteStatus, listed.Journeys[0].RouteProgress)
	}
	if listed.Journeys[0].RouteProgressMessage != "Tracing test corridor" {
		t.Fatalf("progress message: got %q", listed.Journeys[0].RouteProgressMessage)
	}

	close(matcher.release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		journey, err := database.GetJourney(context.Background(), imported.Journey.ID)
		if err != nil {
			t.Fatal(err)
		}
		if journey.RouteStatus == "matched" {
			if journey.RouteProgress != 100 {
				t.Fatalf("completed progress: got %d, want 100", journey.RouteProgress)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("route did not complete: last status %q", journey.RouteStatus)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type blockingRouteMatcher struct {
	started chan struct{}
	release chan struct{}
}

func (m *blockingRouteMatcher) MatchWithProgress(
	ctx context.Context,
	_ model.Journey,
	progress routes.ProgressFunc,
) (model.RouteUpdate, error) {
	progress(55, "Tracing test corridor")
	close(m.started)
	select {
	case <-ctx.Done():
		return model.RouteUpdate{}, ctx.Err()
	case <-m.release:
	}
	return model.RouteUpdate{
		Status:   "matched",
		Provider: "test network",
		Summary:  "test route",
		GeoJSON:  json.RawMessage(`{"type":"FeatureCollection","features":[]}`),
	}, nil
}

func TestHealthReportsMailPollingDisabled(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	app, err := New(database, routes.NewMatcher(""), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("got %d, want %d", response.Code, http.StatusOK)
	}
	var result struct {
		OK          bool `json:"ok"`
		MailPolling struct {
			Configured bool `json:"configured"`
		} `json:"mailPolling"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.MailPolling.Configured {
		t.Fatalf("unexpected health response: %+v", result)
	}
}

type fakeMailPoller struct {
	database *store.Store
	raw      []byte
	err      error
	polls    chan struct{}
}

func (p *fakeMailPoller) Poll(ctx context.Context) (mailpoll.Report, error) {
	defer func() { p.polls <- struct{}{} }()
	if p.err != nil {
		return mailpoll.Report{}, p.err
	}
	// Stores the journey as a command-line import would: pending, not queued.
	result, err := (&ingest.Service{Store: p.database}).Import(ctx, p.raw, ingest.Source{Kind: "gmail", Name: "gmail-1.eml"})
	return mailpoll.Report{New: 1, Imported: 1, Journeys: result.Created}, err
}

func TestMailPollerQueuesNewJourneysForRouteMatching(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	raw, err := os.ReadFile(filepath.Join("..", "emailparse", "testdata", "easyride.eml"))
	if err != nil {
		t.Fatal(err)
	}
	poller := &fakeMailPoller{database: database, raw: raw, polls: make(chan struct{}, 1)}
	matcher := &blockingRouteMatcher{started: make(chan struct{}), release: make(chan struct{})}
	app, err := NewWithConfig(database, matcher, Config{MailPoller: poller, MailPollInterval: time.Hour}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	<-poller.polls
	select {
	case <-matcher.started:
	case <-time.After(5 * time.Second):
		t.Fatal("route worker did not pick up the polled journey")
	}
	close(matcher.release)

	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	var health struct {
		OK          bool `json:"ok"`
		MailPolling struct {
			Configured    bool   `json:"configured"`
			LastSuccessAt string `json:"lastSuccessAt"`
		} `json:"mailPolling"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !health.OK || !health.MailPolling.Configured || health.MailPolling.LastSuccessAt == "" {
		t.Fatalf("unexpected health after a poll: %d %s", response.Code, response.Body.String())
	}
}

func TestHealthFailsWhenMailPollingIsStale(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	poller := &fakeMailPoller{err: fmt.Errorf("invalid_grant"), polls: make(chan struct{}, 1)}
	app, err := NewWithConfig(database, routes.NewMatcher(""), Config{MailPoller: poller, MailPollInterval: time.Hour}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	<-poller.polls
	// Pretend the server has been failing to poll for longer than allowed.
	app.pollMu.Lock()
	app.poll.startedAt = time.Now().Add(-5 * time.Hour)
	app.pollMu.Unlock()

	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "invalid_grant") {
		t.Fatalf("got %d %s, want 503 naming the poll error", response.Code, response.Body.String())
	}
}

func TestBasicAuthenticationProtectsDashboardButNotHealth(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	app, err := NewWithConfig(database, routes.NewMatcher(""), Config{
		AuthUsername: "owner", AuthPassword: "strong-password",
	}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}

	unauthenticated := httptest.NewRecorder()
	app.Handler().ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodGet, "/api/journeys", nil))
	if unauthenticated.Code != http.StatusUnauthorized || unauthenticated.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("unauthenticated response: code=%d headers=%v", unauthenticated.Code, unauthenticated.Header())
	}
	authenticatedRequest := httptest.NewRequest(http.MethodGet, "/api/journeys", nil)
	authenticatedRequest.SetBasicAuth("owner", "strong-password")
	authenticated := httptest.NewRecorder()
	app.Handler().ServeHTTP(authenticated, authenticatedRequest)
	if authenticated.Code != http.StatusOK {
		t.Fatalf("authenticated response: got %d, want 200", authenticated.Code)
	}
	health := httptest.NewRecorder()
	app.Handler().ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("health response: got %d, want 200", health.Code)
	}
}

func TestCrossOriginMutationIsRejected(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	app, err := NewWithConfig(database, routes.NewMatcher(""), Config{
		AuthUsername: "owner", AuthPassword: "strong-password",
	}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "https://journeys.example.com/api/import", nil)
	request.Host = "journeys.example.com"
	request.Header.Set("Origin", "https://attacker.example")
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	request.SetBasicAuth("owner", "strong-password")
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("got %d, want %d: %s", response.Code, http.StatusForbidden, response.Body.String())
	}
}

func uploadEmail(t *testing.T, handler http.Handler, raw []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("email", "easyride.eml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/import", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestRequeueRoutesQueuesFailedRoutesOnce(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	rawError := `transport API returned 400 Bad Request: {"errors":[{"message":"The router answered 400: {\"error\":\"query time 2026-11-29 09:08 is outside of loaded timetable window [2026-12-03 00:00, 2027-05-03 00:00[\"}"}]}`
	for index := range 2 {
		journey, _, err := database.InsertJourney(ctx, model.Journey{
			SourceHash: fmt.Sprintf("failed-%d", index), EmailSubject: "EasyRide Kaufquittung",
			JourneyDate: "2026-11-29", OriginName: "Sierre, Bahnhof", DestinationName: "Leuk",
			ValidFrom: "2026-11-29T10:08:00+01:00", ValidTo: "2026-11-29T10:58:00+01:00",
			Currency: "CHF", RouteStatus: "pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.UpdateRoute(ctx, journey.ID, model.RouteUpdate{Status: "error", Summary: rawError}); err != nil {
			t.Fatal(err)
		}
	}
	app, err := NewWithConfig(database, routes.NewMatcher(""), Config{
		AuthUsername: "owner", AuthPassword: "strong-password",
	}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()

	listRequest := httptest.NewRequest(http.MethodGet, "/api/journeys", nil)
	listRequest.SetBasicAuth("owner", "strong-password")
	listResponse := httptest.NewRecorder()
	handler.ServeHTTP(listResponse, listRequest)
	var listed struct {
		Journeys []model.Journey `json:"journeys"`
	}
	if err := json.Unmarshal(listResponse.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Journeys) != 2 || listed.Journeys[0].RouteFailure != "Timetable for this date is not published" || listed.Journeys[0].RouteSummary != rawError {
		t.Fatalf("listed failure: %+v", listed.Journeys)
	}

	requeue := func(origin string) (int, map[string]any) {
		request := httptest.NewRequest(http.MethodPost, "https://journeys.example.com/api/routes/requeue", nil)
		request.Host = "journeys.example.com"
		request.Header.Set("Origin", origin)
		request.SetBasicAuth("owner", "strong-password")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		var result map[string]any
		_ = json.Unmarshal(response.Body.Bytes(), &result)
		return response.Code, result
	}
	if code, _ := requeue("https://attacker.example"); code != http.StatusForbidden {
		t.Fatalf("cross-origin requeue: got %d, want %d", code, http.StatusForbidden)
	}
	code, first := requeue("https://journeys.example.com")
	if code != http.StatusAccepted || first["queued"] != float64(2) || first["active"] != float64(2) {
		t.Fatalf("first requeue: %d %v", code, first)
	}
	code, second := requeue("https://journeys.example.com")
	if code != http.StatusAccepted || second["queued"] != float64(0) || second["active"] != float64(2) {
		t.Fatalf("repeated requeue: %d %v", code, second)
	}
}

// fakeReparser stands in for the Gmail poller's reparse pass.
type fakeReparser struct {
	fakeMailPoller
	since []time.Time
}

func (p *fakeReparser) Poll(context.Context) (mailpoll.Report, error) {
	return mailpoll.Report{}, nil
}

func (p *fakeReparser) ReparseSince(_ context.Context, since time.Time) (mailpoll.Report, error) {
	p.since = append(p.since, since)
	return mailpoll.Report{Matched: 3, Reparsed: 3, Updated: 2, Requeued: 1}, nil
}

func TestReparseEndpointIsGuardedAndRunsThePass(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	reparser := &fakeReparser{}
	app, err := NewWithConfig(database, routes.NewMatcher(""), Config{
		AuthUsername: "owner", AuthPassword: "strong-password",
		MailPoller: reparser, MailPollInterval: time.Hour,
	}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()
	post := func(target, origin string, authenticated bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "https://journeys.example.com"+target, nil)
		request.Host = "journeys.example.com"
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		if authenticated {
			request.SetBasicAuth("owner", "strong-password")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if response := post("/api/gmail/reparse?since=2026-01-01", "", false); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: got %d", response.Code)
	}
	if response := post("/api/gmail/reparse?since=2026-01-01", "https://attacker.example", true); response.Code != http.StatusForbidden {
		t.Fatalf("cross-origin: got %d", response.Code)
	}
	if response := post("/api/gmail/reparse", "", true); response.Code != http.StatusBadRequest {
		t.Fatalf("without since: got %d", response.Code)
	}
	if len(reparser.since) != 0 {
		t.Fatalf("a refused request ran the pass: %v", reparser.since)
	}
	response := post("/api/gmail/reparse?since=2026-01-01", "", true)
	if response.Code != http.StatusOK {
		t.Fatalf("reparse: got %d: %s", response.Code, response.Body.String())
	}
	var result struct {
		Report mailpoll.Report `json:"report"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Report.Updated != 2 || len(reparser.since) != 1 || reparser.since[0].Format("2006-01-02") != "2026-01-01" {
		t.Fatalf("reparse result %s, since %v", response.Body.String(), reparser.since)
	}
}

func TestReparseEndpointNeedsGmail(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	app, err := New(database, routes.NewMatcher(""), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/gmail/reparse?since=2026-01-01", nil))
	if response.Code != http.StatusConflict {
		t.Fatalf("got %d: %s", response.Code, response.Body.String())
	}
}
