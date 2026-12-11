package httpapp

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"billett/internal/mailpoll"
	"billett/internal/model"
	"billett/internal/routes"
	"billett/internal/store"
)

const (
	apiHost     = "journeys.example.com"
	apiUser     = "owner"
	apiPassword = "strong-password"
)

func dashboardFixture(t *testing.T, config Config) (*store.Store, http.Handler, []model.Journey) {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	journeys := make([]model.Journey, 0, 2)
	for index := range 2 {
		journey, _, err := database.InsertJourney(ctx, model.Journey{
			SourceHash: fmt.Sprintf("ticket-%d", index), EmailSubject: "Ihr Online-Kauf bei der SBB",
			JourneyDate: "2026-10-03", OriginName: "Lausanne", DestinationName: "Genève",
			ValidFrom: "2026-10-03T00:00:00+02:00", ValidTo: "2026-10-04T05:00:00+02:00",
			PriceCents: 2240, Currency: "CHF", EvidenceType: "ticket", OccurrenceStatus: "unconfirmed",
			TimeSource: "validity_window", RouteStatus: "pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		journey, err = database.UpdateRoute(ctx, journey.ID, model.RouteUpdate{
			Status: "matched", Summary: "IR 90 · 12:15–12:51",
			GeoJSON: json.RawMessage(`{"type":"FeatureCollection","features":[{"type":"Feature","properties":{"mode":"IR"},"geometry":{"type":"LineString","coordinates":[[6.629,46.517],[6.142,46.21]]}}]}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		journeys = append(journeys, journey)
	}
	config.AuthUsername, config.AuthPassword = apiUser, apiPassword
	app, err := NewWithConfig(database, routes.NewMatcher(""), config, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if config.MailPoller != nil {
		runCtx, cancel := context.WithCancel(ctx)
		t.Cleanup(cancel)
		if err := app.Start(runCtx); err != nil {
			t.Fatal(err)
		}
	}
	return database, app.Handler(), journeys
}

// send issues a request as the dashboard would: authenticated and from its own
// origin, unless origin names another one.
func send(handler http.Handler, method, target, body, origin string, authenticated bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "https://"+apiHost+target, strings.NewReader(body))
	request.Host = apiHost
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if authenticated {
		request.SetBasicAuth(apiUser, apiPassword)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestBulkJourneyPatchConfirmsInOneRequest(t *testing.T) {
	database, handler, journeys := dashboardFixture(t, Config{})
	body := fmt.Sprintf(`{"journeys":[{"id":%q,"occurrenceStatus":"confirmed"},{"id":%q,"occurrenceStatus":"confirmed"}]}`,
		journeys[0].ID, journeys[1].ID)

	if response := send(handler, http.MethodPatch, "/api/journeys", body, "https://"+apiHost, false); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated bulk patch: got %d", response.Code)
	}
	if response := send(handler, http.MethodPatch, "/api/journeys", body, "https://attacker.example", true); response.Code != http.StatusForbidden {
		t.Fatalf("cross-origin bulk patch: got %d", response.Code)
	}

	response := send(handler, http.MethodPatch, "/api/journeys", body, "https://"+apiHost, true)
	if response.Code != http.StatusOK {
		t.Fatalf("bulk patch: %d %s", response.Code, response.Body)
	}
	var result struct {
		Journeys []model.Journey `json:"journeys"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Journeys) != 2 {
		t.Fatalf("bulk patch answered %d journeys", len(result.Journeys))
	}
	for _, journey := range result.Journeys {
		// Confirming does not change what the matcher reads, so the planned
		// route now counts as it is instead of being rebuilt.
		if journey.OccurrenceStatus != "confirmed" || journey.EvidenceType != "ticket" || journey.RouteStatus != "matched" {
			t.Fatalf("confirmed journey: %+v", journey)
		}
	}

	invalid := fmt.Sprintf(`{"journeys":[{"id":%q,"occurrenceStatus":"excluded"},{"id":%q,"occurrenceStatus":"maybe"}]}`,
		journeys[0].ID, journeys[1].ID)
	if response := send(handler, http.MethodPatch, "/api/journeys", invalid, "", true); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid bulk patch: got %d", response.Code)
	}
	unchanged, err := database.GetJourney(context.Background(), journeys[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.OccurrenceStatus != "confirmed" {
		t.Fatalf("a rejected bulk patch changed a journey: %+v", unchanged)
	}
	if response := send(handler, http.MethodPatch, "/api/journeys", `{"journeys":[{"id":"x","price":1}]}`, "", true); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: got %d", response.Code)
	}
}

func TestExportDownloadsTheJourneyLog(t *testing.T) {
	_, handler, journeys := dashboardFixture(t, Config{})
	if response := send(handler, http.MethodGet, "/api/export?format=csv", "", "", false); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated export: got %d", response.Code)
	}
	response := send(handler, http.MethodGet, "/api/export?format=csv", "", "", true)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment; filename=\"billett-journeys-") {
		t.Fatalf("csv export: %d %v", response.Code, response.Header())
	}
	rows, err := csv.NewReader(response.Body).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(journeys)+1 || rows[0][0] != "id" {
		t.Fatalf("csv export rows: %v", rows)
	}
	geo := send(handler, http.MethodGet, "/api/export?format=geojson", "", "", true)
	if geo.Code != http.StatusOK || geo.Header().Get("Content-Type") != "application/geo+json" || !strings.Contains(geo.Body.String(), `"FeatureCollection"`) {
		t.Fatalf("geojson export: %d %s", geo.Code, geo.Body)
	}
	if response := send(handler, http.MethodGet, "/api/export?format=xlsx", "", "", true); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown export format: got %d", response.Code)
	}
}

type countingPoller struct{ polls chan struct{} }

func (p *countingPoller) Poll(context.Context) (mailpoll.Report, error) {
	p.polls <- struct{}{}
	return mailpoll.Report{}, nil
}

func TestCheckGmailNowRunsAPass(t *testing.T) {
	_, withoutPolling, _ := dashboardFixture(t, Config{})
	if response := send(withoutPolling, http.MethodPost, "/api/gmail/poll", "", "", true); response.Code != http.StatusConflict {
		t.Fatalf("check without polling: got %d", response.Code)
	}

	poller := &countingPoller{polls: make(chan struct{}, 4)}
	_, handler, _ := dashboardFixture(t, Config{MailPoller: poller, MailPollInterval: time.Hour})
	waitForPoll := func(what string) {
		t.Helper()
		select {
		case <-poller.polls:
		case <-time.After(5 * time.Second):
			t.Fatalf("no polling pass %s", what)
		}
	}
	waitForPoll("at start")
	if response := send(handler, http.MethodPost, "/api/gmail/poll", "", "https://attacker.example", true); response.Code != http.StatusForbidden {
		t.Fatalf("cross-origin check: got %d", response.Code)
	}
	if response := send(handler, http.MethodPost, "/api/gmail/poll", "", "https://"+apiHost, true); response.Code != http.StatusAccepted {
		t.Fatalf("check now: got %d", response.Code)
	}
	// The interval is an hour, so only the request can have started this pass.
	waitForPoll("after Check now")
}
