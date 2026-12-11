package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"billett/internal/model"
)

func insertRouteFixture(t *testing.T, database *Store, name string, update *model.RouteUpdate) model.Journey {
	t.Helper()
	journey, _, err := database.InsertJourney(context.Background(), model.Journey{
		SourceHash: name, MessageID: "<" + name + "@example.test>", EmailSubject: "EasyRide Kaufquittung",
		JourneyDate: "2026-11-29", OriginName: "Sierre, Bahnhof", DestinationName: "Leuk",
		ValidFrom: "2026-11-29T10:08:00+01:00", ValidTo: "2026-11-29T10:58:00+01:00",
		PriceCents: 860, Currency: "CHF", RouteStatus: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	if update != nil {
		journey, err = database.UpdateRoute(context.Background(), journey.ID, *update)
		if err != nil {
			t.Fatal(err)
		}
	}
	return journey
}

func TestRequeueRoutesQueuesFailedAndUnbuiltOnce(t *testing.T) {
	ctx := context.Background()
	database, err := Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	geometry := json.RawMessage(`{"type":"FeatureCollection","features":[]}`)
	rawError := `transport API returned 400 Bad Request: {"errors":[{"message":"The router answered 400: {\"error\":\"query time 2026-11-29 09:08 is outside of loaded timetable window [2026-12-03 00:00, 2027-05-03 00:00[\"}"}]}`
	failed := insertRouteFixture(t, database, "failed", &model.RouteUpdate{Status: "error", Summary: rawError})
	unbuilt := insertRouteFixture(t, database, "unbuilt", nil)
	matched := insertRouteFixture(t, database, "matched", &model.RouteUpdate{Status: "matched", GeoJSON: geometry, Summary: "S 23 · 10:14–10:55"})
	running := insertRouteFixture(t, database, "running", nil)
	if _, err := database.QueueRoute(ctx, running.ID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := database.ClaimNextRoute(ctx); err != nil || !found {
		t.Fatalf("claim: found %v, err %v", found, err)
	}

	stored, err := database.GetJourney(ctx, failed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.RouteSummary != rawError {
		t.Fatalf("stored error changed: %q", stored.RouteSummary)
	}
	if stored.RouteFailure != "Timetable for this date is not published" {
		t.Fatalf("failure reason: got %q", stored.RouteFailure)
	}

	queued, err := database.RequeueRoutes(ctx, RequeueFailed)
	if err != nil {
		t.Fatal(err)
	}
	if queued != 2 {
		t.Fatalf("first requeue: got %d, want the failed and the unbuilt journey", queued)
	}
	again, err := database.RequeueRoutes(ctx, RequeueFailed)
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("second requeue: got %d, want 0", again)
	}
	active, err := database.ActiveRoutes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if active != 3 {
		t.Fatalf("active routes: got %d, want 3", active)
	}
	for id, want := range map[string]string{failed.ID: "queued", unbuilt.ID: "queued", matched.ID: "matched", running.ID: "matching"} {
		journey, err := database.GetJourney(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if journey.RouteStatus != want {
			t.Errorf("journey %s: status %q, want %q", id, journey.RouteStatus, want)
		}
	}

	all, err := database.RequeueRoutes(ctx, RequeueAll)
	if err != nil {
		t.Fatal(err)
	}
	if all != 1 {
		t.Fatalf("requeue all: got %d, want only the matched journey", all)
	}
	if _, err := database.RequeueRoutes(ctx, "everything"); err == nil {
		t.Fatal("an unknown scope was accepted")
	}
}

func TestFindComparableRouteSkipsTheJourneyItself(t *testing.T) {
	ctx := context.Background()
	database, err := Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	geometry := json.RawMessage(`{"type":"FeatureCollection","features":[]}`)
	own := insertRouteFixture(t, database, "own", &model.RouteUpdate{Status: "ambiguous", GeoJSON: geometry, Summary: "walk · S 23 · 04:59–05:40"})
	if _, found, err := database.FindComparableRoute(ctx, own.ID, "Sierre, Bahnhof", "Leuk", nil); err != nil || found {
		t.Fatalf("found %v, err %v: the journey's own route was reused", found, err)
	}
	other := insertRouteFixture(t, database, "other", &model.RouteUpdate{Status: "matched", Confidence: 0.9, GeoJSON: geometry, Summary: "S 23"})
	if _, found, err := database.FindComparableRoute(ctx, own.ID, "Sierre, Bahnhof", "Leuk", nil); err != nil || !found {
		t.Fatalf("found %v, err %v: the other journey %s on the corridor was not reused", found, err, other.ID)
	}
	// A ticket via another station takes another line.
	if _, found, err := database.FindComparableRoute(ctx, own.ID, "Sierre, Bahnhof", "Leuk", []string{"Gampel AG"}); err != nil || found {
		t.Fatalf("found %v, err %v: a route without the via station was reused", found, err)
	}
}
