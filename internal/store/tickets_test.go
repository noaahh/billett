package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"billett/internal/model"
)

// Every station, name, date and amount below is invented.

func openTestStore(t *testing.T) *Store {
	t.Helper()
	database, err := Open(filepath.Join(t.TempDir(), "billett.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

func parsedTicket(name string) model.Journey {
	return model.Journey{
		SourceHash: name, MessageID: "<" + name + "@example.test>", EmailSubject: "Ihr Online-Kauf bei der SBB",
		JourneyDate: "2026-10-18", OriginName: "Lausanne", DestinationName: "Zermatt",
		Via:       []string{"Montreux", "Visp"},
		ValidFrom: "2026-10-18T00:00:00+02:00", ValidTo: "2026-10-19T05:00:00+02:00",
		TravelClass: "2. Klasse", FareProduct: "Sparbillett", PriceCents: 3120, Currency: "CHF",
		EvidenceType: "ticket", OccurrenceStatus: "unconfirmed", TimeSource: "validity_window",
		Coverage: model.CoverageRoute, RouteStatus: "pending",
	}
}

func TestMigrationRepairsVersionTwoTicketLayouts(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	geometry := `{"type":"FeatureCollection","features":[]}`
	// The rows exactly as parser version 2 stored the two layouts.
	for _, row := range []struct{ id, product, origin, destination string }{
		{"via", "Lausanne", "via Montreux - BUS - Visp", "Zermatt"},
		{"pass", "Erika Muster", "03.03.1985", "Tageskarte zum Halbtax"},
		{"plain", "Streckenbillett", "Thun", "Spiez"},
	} {
		if _, err := database.db.ExecContext(ctx, `
INSERT INTO journeys (id, source_hash, email_subject, journey_date, origin_name, destination_name,
    valid_from, valid_to, fare_product, price_cents, evidence_type, occurrence_status, time_source,
    route_status, route_geojson, route_summary, created_at, updated_at)
VALUES (?, ?, 'Ihr Online-Kauf bei der SBB', '2026-10-18', ?, ?, '2026-10-18T00:00:00+02:00',
    '2026-10-19T05:00:00+02:00', ?, 1000, 'ticket', 'unconfirmed', 'validity_window', 'estimated', ?,
    'old route', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`,
			row.id, row.id, row.origin, row.destination, row.product, geometry); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.migrateTicketRoutes(ctx); err != nil {
		t.Fatal(err)
	}

	via, _ := database.GetJourney(ctx, "via")
	if via.OriginName != "Lausanne" || via.DestinationName != "Zermatt" || !slices.Equal(via.Via, []string{"Montreux", "Visp"}) {
		t.Fatalf("via ticket: %q to %q via %q", via.OriginName, via.DestinationName, via.Via)
	}
	if via.FareProduct != "" || via.RouteStatus != "pending" || len(via.RouteGeoJSON) != 0 {
		t.Fatalf("via ticket keeps its wrong route or product: %q %q %s", via.FareProduct, via.RouteStatus, via.RouteGeoJSON)
	}

	pass, _ := database.GetJourney(ctx, "pass")
	if pass.Coverage != model.CoverageNetwork || pass.FareProduct != "Tageskarte zum Halbtax" ||
		pass.OriginName != "" || pass.DestinationName != "" || pass.RouteStatus != model.RouteNotApplicable {
		t.Fatalf("day pass: %+v", pass)
	}
	encoded, _ := json.Marshal(pass)
	if strings.Contains(string(encoded), "1985") || strings.Contains(string(encoded), "Muster") {
		t.Fatalf("day pass still holds the traveller's name or birth date: %s", encoded)
	}
	if pass.PriceCents != 1000 {
		t.Fatalf("day pass lost its price: %d", pass.PriceCents)
	}

	plain, _ := database.GetJourney(ctx, "plain")
	if plain.OriginName != "Thun" || plain.FareProduct != "Streckenbillett" || plain.RouteStatus != "estimated" || plain.Coverage != model.CoverageRoute {
		t.Fatalf("a correct ticket changed: %+v", plain)
	}
}

func TestInsertJourneyRejectsDateAsStation(t *testing.T) {
	database := openTestStore(t)
	ticket := parsedTicket("dated")
	ticket.OriginName = "03.03.1985"
	if _, _, err := database.InsertJourney(context.Background(), ticket); err == nil || !strings.Contains(err.Error(), "looks like a date") {
		t.Fatalf("got %v, want a date rejected as a station", err)
	}
}

func TestNetworkTicketIsNeverQueuedForRouteMatching(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	pass := parsedTicket("pass")
	pass.Coverage = model.CoverageNetwork
	pass.OriginName, pass.DestinationName, pass.Via = "", "", nil
	pass.FareProduct = "Spartageskarte"
	stored, _, err := database.InsertJourney(ctx, pass)
	if err != nil {
		t.Fatal(err)
	}
	if stored.RouteStatus != model.RouteNotApplicable {
		t.Fatalf("route status: got %q", stored.RouteStatus)
	}
	if _, err := database.QueueRoute(ctx, stored.ID); !errors.Is(err, ErrNoFixedRoute) {
		t.Fatalf("queue route: got %v, want ErrNoFixedRoute", err)
	}
	for _, scope := range []string{RequeueFailed, RequeueAll} {
		if queued, err := database.RequeueRoutes(ctx, scope); err != nil || queued != 0 {
			t.Fatalf("requeue %s: queued %d, err %v", scope, queued, err)
		}
	}
	if _, found, err := database.ClaimNextRoute(ctx); err != nil || found {
		t.Fatalf("claim: found %v, err %v", found, err)
	}
	origin := "Bern"
	if _, err := database.PatchJourney(ctx, stored.ID, model.JourneyPatch{OriginName: &origin}); err == nil {
		t.Fatal("a station was added to a day pass")
	}
	confirmed := "confirmed"
	patched, err := database.PatchJourney(ctx, stored.ID, model.JourneyPatch{OccurrenceStatus: &confirmed})
	if err != nil {
		t.Fatal(err)
	}
	if patched.RouteStatus != model.RouteNotApplicable {
		t.Fatalf("confirming the pass queued a route: %q", patched.RouteStatus)
	}
}

func TestPatchJourneyRecordsEditedFields(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	stored, _, err := database.InsertJourney(ctx, parsedTicket("edited"))
	if err != nil {
		t.Fatal(err)
	}
	same := "Lausanne"
	destination := "Täsch"
	notes := "Took the shuttle for the last leg"
	patched, err := database.PatchJourney(ctx, stored.ID, model.JourneyPatch{OriginName: &same, DestinationName: &destination, Notes: &notes})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(patched.EditedFields, []string{"destinationName", "notes"}) {
		t.Fatalf("edited fields: got %q", patched.EditedFields)
	}
	dated := "15.06.1990"
	if _, err := database.PatchJourney(ctx, stored.ID, model.JourneyPatch{DestinationName: &dated}); err == nil {
		t.Fatal("a date was accepted as a destination")
	}
}

func TestReparseJourneyUpdatesInPlaceAndKeepsOwnerChanges(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	// What parser version 2 stored for this ticket, after the owner
	// confirmed it, wrote a note and corrected the validity end.
	wrong := parsedTicket("ticket-1")
	wrong.FareProduct = "Lausanne"
	wrong.OriginName = "Montreux"
	wrong.Via = nil
	stored, _, err := database.InsertJourney(ctx, wrong)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateRoute(ctx, stored.ID, model.RouteUpdate{Status: "estimated", GeoJSON: json.RawMessage(`{"type":"FeatureCollection","features":[]}`)}); err != nil {
		t.Fatal(err)
	}
	confirmed, notes, validTo := "confirmed", "With friends", "2026-10-18T20:00:00+02:00"
	if _, err := database.PatchJourney(ctx, stored.ID, model.JourneyPatch{OccurrenceStatus: &confirmed, Notes: &notes, ValidTo: &validTo}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateRoute(ctx, stored.ID, model.RouteUpdate{Status: "estimated", GeoJSON: json.RawMessage(`{"type":"FeatureCollection","features":[]}`)}); err != nil {
		t.Fatal(err)
	}

	outcome, err := database.ReparseJourney(ctx, parsedTicket("ticket-1"))
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Created || !outcome.Changed || !outcome.Requeued {
		t.Fatalf("outcome: %+v", outcome)
	}
	got := outcome.Journey
	if got.ID != stored.ID {
		t.Fatalf("reparse made a new journey %s, want %s updated", got.ID, stored.ID)
	}
	if got.OriginName != "Lausanne" || got.FareProduct != "Sparbillett" || !slices.Equal(got.Via, []string{"Montreux", "Visp"}) {
		t.Fatalf("parsed values not applied: %q %q %q", got.OriginName, got.FareProduct, got.Via)
	}
	if got.OccurrenceStatus != "confirmed" || got.Notes != notes || got.ValidTo != validTo {
		t.Fatalf("owner changes lost: %q %q %q", got.OccurrenceStatus, got.Notes, got.ValidTo)
	}
	if got.RouteStatus != "queued" {
		t.Fatalf("route status: got %q, want queued", got.RouteStatus)
	}

	// Parsing the same email once more changes nothing and leaves the
	// queued route alone.
	again, err := database.ReparseJourney(ctx, parsedTicket("ticket-1"))
	if err != nil {
		t.Fatal(err)
	}
	if again.Changed || again.Requeued || again.Created {
		t.Fatalf("second reparse: %+v", again)
	}

	// A ticket that failed to parse before is created.
	fresh, err := database.ReparseJourney(ctx, parsedTicket("ticket-2"))
	if err != nil {
		t.Fatal(err)
	}
	if !fresh.Created {
		t.Fatalf("new ticket: %+v", fresh)
	}
}

func TestReparseTurnsMisreadDayPassIntoNetworkTicket(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	// Version 2 could not store this today: the date is rejected. Insert it
	// as the old rows are.
	if _, err := database.db.ExecContext(ctx, `
INSERT INTO journeys (id, source_hash, message_id, email_subject, journey_date, origin_name, destination_name,
    valid_from, valid_to, fare_product, price_cents, evidence_type, occurrence_status, time_source,
    route_status, route_summary, created_at, updated_at)
VALUES ('old-pass', 'pass-hash', '<pass@example.test>', 'Ihr Online-Kauf bei der SBB', '2027-03-21', '03.03.1985',
    'Tageskarte zum Halbtax', '2027-03-21T00:00:00+01:00', '2027-03-22T05:00:00+01:00', 'Erika Muster', 5200,
    'ticket', 'unconfirmed', 'validity_window', 'error', 'transport API returned no route candidates',
    '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	parsed := model.Journey{
		SourceHash: "pass-hash", MessageID: "<pass@example.test>", EmailSubject: "Ihr Online-Kauf bei der SBB",
		JourneyDate: "2027-03-21", ValidFrom: "2027-03-21T00:00:00+01:00", ValidTo: "2027-03-22T05:00:00+01:00",
		FareProduct: "Tageskarte zum Halbtax", TravelClass: "2. Klasse", PriceCents: 5200, Currency: "CHF",
		EvidenceType: "ticket", OccurrenceStatus: "unconfirmed", TimeSource: "validity_window",
		Coverage: model.CoverageNetwork, RouteStatus: model.RouteNotApplicable,
	}
	outcome, err := database.ReparseJourney(ctx, parsed)
	if err != nil {
		t.Fatal(err)
	}
	got := outcome.Journey
	if got.Coverage != model.CoverageNetwork || got.OriginName != "" || got.RouteStatus != model.RouteNotApplicable ||
		got.RouteSummary != "" || got.FareProduct != "Tageskarte zum Halbtax" {
		t.Fatalf("day pass after reparse: %+v", got)
	}
}

func TestSupplementKeepsStationsAndIsNeverQueued(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	bicycle := parsedTicket("bicycle")
	bicycle.Coverage = model.CoverageSupplement
	bicycle.FareReduction = "Velo"
	stored, _, err := database.InsertJourney(ctx, bicycle)
	if err != nil {
		t.Fatal(err)
	}
	if stored.RouteStatus != model.RouteNotApplicable || stored.OriginName != "Lausanne" {
		t.Fatalf("stored supplement: status %q, origin %q", stored.RouteStatus, stored.OriginName)
	}
	if _, err := database.QueueRoute(ctx, stored.ID); !errors.Is(err, ErrNoFixedRoute) {
		t.Fatalf("queue route: got %v, want ErrNoFixedRoute", err)
	}
	if queued, err := database.RequeueRoutes(ctx, RequeueAll); err != nil || queued != 0 {
		t.Fatalf("requeue: queued %d, err %v", queued, err)
	}
	// Its stations can be corrected; no route is queued for them.
	origin := "Sion"
	patched, err := database.PatchJourney(ctx, stored.ID, model.JourneyPatch{OriginName: &origin})
	if err != nil {
		t.Fatal(err)
	}
	if patched.OriginName != "Sion" || patched.RouteStatus != model.RouteNotApplicable {
		t.Fatalf("patched supplement: origin %q, status %q", patched.OriginName, patched.RouteStatus)
	}
	bad := "Wagen 4"
	if _, err := database.PatchJourney(ctx, stored.ID, model.JourneyPatch{OriginName: &bad}); err == nil {
		t.Fatal("a seat was accepted as a supplement's station")
	}
}

func TestReparseTurnsMisreadReservationIntoSupplement(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	// Version 5 stored a bicycle-space reservation with its carriage and
	// place as the stations, and queued a route between them.
	if _, err := database.db.ExecContext(ctx, `
INSERT INTO journeys (id, source_hash, message_id, email_subject, journey_date, origin_name, destination_name,
    valid_from, valid_to, fare_product, price_cents, evidence_type, occurrence_status, time_source,
    route_status, route_summary, created_at, updated_at)
VALUES ('old-reservation', 'reservation-hash', '<order@example.test>#ticket-1', 'Ihr Online-Kauf bei der SBB',
    '2027-04-11', 'Wagen 4', 'Platz 21 Velohaken unten', '2027-04-11T08:12:00+02:00', '2027-04-11T09:20:00+02:00',
    'Yverdon-les-Bains', 200, 'ticket', 'unconfirmed', 'validity_window', 'error',
    'transport API returned no route candidates', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	parsed := parsedTicket("reservation-hash")
	parsed.MessageID = "<order@example.test>#ticket-1"
	parsed.JourneyDate, parsed.ValidFrom, parsed.ValidTo = "2027-04-11", "2027-04-11T08:12:00+02:00", "2027-04-11T09:20:00+02:00"
	parsed.OriginName, parsed.DestinationName, parsed.Via = "Biel/Bienne", "Yverdon-les-Bains", nil
	parsed.FareProduct, parsed.PriceCents = "Veloplatzreservierung", 200
	parsed.Coverage, parsed.RouteStatus = model.CoverageSupplement, model.RouteNotApplicable
	outcome, err := database.ReparseJourney(ctx, parsed)
	if err != nil {
		t.Fatal(err)
	}
	got := outcome.Journey
	if outcome.Created || got.ID != "old-reservation" {
		t.Fatalf("reparse created a second record: %+v", outcome)
	}
	if got.Coverage != model.CoverageSupplement || got.OriginName != "Biel/Bienne" ||
		got.RouteStatus != model.RouteNotApplicable || got.RouteSummary != "" || outcome.Requeued {
		t.Fatalf("reservation after reparse: %+v", got)
	}
}
