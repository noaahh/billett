package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"billett/internal/model"
)

func insertTicketFixture(t *testing.T, database *Store, name string) model.Journey {
	t.Helper()
	ctx := context.Background()
	journey, _, err := database.InsertJourney(ctx, model.Journey{
		SourceHash: name, MessageID: "<" + name + "@example.test>", EmailSubject: "Ihr Online-Kauf bei der SBB",
		JourneyDate: "2026-10-03", OriginName: "Lausanne", DestinationName: "Genève",
		ValidFrom: "2026-10-03T00:00:00+02:00", ValidTo: "2026-10-04T05:00:00+02:00",
		PriceCents: 2240, Currency: "CHF", EvidenceType: "ticket", OccurrenceStatus: "unconfirmed",
		TimeSource: "validity_window", RouteStatus: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	journey, err = database.UpdateRoute(ctx, journey.ID, model.RouteUpdate{
		Status: "matched", Provider: "transport.opendata.ch stop sequence", Confidence: 0.9,
		Summary: "IR 90 · 12:15–12:51",
		GeoJSON: json.RawMessage(`{"type":"FeatureCollection","features":[]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return journey
}

func TestPatchJourneysKeepsRouteUnlessMatcherInputsChange(t *testing.T) {
	ctx := context.Background()
	database, err := Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	first := insertTicketFixture(t, database, "first")
	second := insertTicketFixture(t, database, "second")

	confirmed := "confirmed"
	// The dashboard sends UTC; the same instant must not count as a change.
	sameStart := "2026-10-02T22:00:00Z"
	patched, err := database.PatchJourneys(ctx, []model.JourneyUpdate{
		{ID: first.ID, JourneyPatch: model.JourneyPatch{OccurrenceStatus: &confirmed}},
		{ID: second.ID, JourneyPatch: model.JourneyPatch{OccurrenceStatus: &confirmed, ValidFrom: &sameStart}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, journey := range patched {
		if journey.OccurrenceStatus != "confirmed" || journey.RouteStatus != "matched" || len(journey.RouteGeoJSON) == 0 {
			t.Fatalf("confirming must keep the route: %+v", journey)
		}
	}

	destination := "Genève-Aéroport"
	moved, err := database.PatchJourney(ctx, first.ID, model.JourneyPatch{DestinationName: &destination})
	if err != nil {
		t.Fatal(err)
	}
	if moved.RouteStatus != "queued" || len(moved.RouteGeoJSON) != 0 || moved.RouteSummary != "" {
		t.Fatalf("a new destination must rebuild the route: %+v", moved)
	}

	supplied := "user_supplied"
	from, to := "2026-10-03T12:15:00+02:00", "2026-10-03T12:51:00+02:00"
	timed, err := database.PatchJourney(ctx, second.ID, model.JourneyPatch{TimeSource: &supplied, ValidFrom: &from, ValidTo: &to})
	if err != nil {
		t.Fatal(err)
	}
	if timed.RouteStatus != "queued" || timed.TimeSource != "user_supplied" {
		t.Fatalf("new times must rebuild the route: %+v", timed)
	}
}

func TestPatchJourneysAppliesAllOrNothing(t *testing.T) {
	ctx := context.Background()
	database, err := Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	first := insertTicketFixture(t, database, "first")
	second := insertTicketFixture(t, database, "second")

	excluded, invalid := "excluded", "travelled"
	_, err = database.PatchJourneys(ctx, []model.JourneyUpdate{
		{ID: first.ID, JourneyPatch: model.JourneyPatch{OccurrenceStatus: &excluded}},
		{ID: second.ID, JourneyPatch: model.JourneyPatch{OccurrenceStatus: &invalid}},
	})
	if err == nil || !strings.Contains(err.Error(), second.ID) {
		t.Fatalf("invalid update: got %v, want an error naming %s", err, second.ID)
	}
	_, err = database.PatchJourneys(ctx, []model.JourneyUpdate{
		{ID: first.ID, JourneyPatch: model.JourneyPatch{OccurrenceStatus: &excluded}},
		{ID: "missing", JourneyPatch: model.JourneyPatch{OccurrenceStatus: &excluded}},
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown journey: got %v", err)
	}
	unchanged, err := database.GetJourney(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.OccurrenceStatus != "unconfirmed" {
		t.Fatalf("a failed bulk update left a partial change: %+v", unchanged)
	}

	if _, err := database.PatchJourneys(ctx, nil); err == nil {
		t.Fatal("an empty bulk update must be rejected")
	}
	tooMany := make([]model.JourneyUpdate, MaxBulkJourneys+1)
	if _, err := database.PatchJourneys(ctx, tooMany); err == nil {
		t.Fatal("an oversized bulk update must be rejected")
	}
}
