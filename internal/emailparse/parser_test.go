package emailparse

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"billett/internal/model"
)

func TestParseEasyRideReceipt(t *testing.T) {
	raw, err := os.ReadFile("testdata/easyride.eml")
	if err != nil {
		t.Fatal(err)
	}
	journey, err := Parse(raw, "easyride.eml")
	if err != nil {
		t.Fatal(err)
	}

	assertEqual(t, "origin", journey.OriginName, "Zürich HB")
	assertEqual(t, "destination", journey.DestinationName, "Bern")
	assertEqual(t, "journey date", journey.JourneyDate, "2026-07-01")
	assertEqual(t, "valid from", journey.ValidFrom, "2026-07-01T10:17:00+02:00")
	assertEqual(t, "valid to", journey.ValidTo, "2026-07-01T11:15:00+02:00")
	assertEqual(t, "fare product", journey.FareProduct, "Einzelbillett")
	assertEqual(t, "fare reduction", journey.FareReduction, "2. Klasse, Halbtax-Abo")
	assertEqual(t, "payment", journey.PaymentMethod, "Halbtax PLUS")
	assertEqual(t, "message ID", journey.MessageID, "<sanitized-easyride@example.test>")
	if journey.PriceCents != 2550 {
		t.Fatalf("price: got %d, want 2550", journey.PriceCents)
	}
	if len(journey.SourceHash) != 64 {
		t.Fatalf("source hash length: got %d, want 64", len(journey.SourceHash))
	}
}

func TestParseEasyRideReceiptWithSeveralRides(t *testing.T) {
	raw, err := os.ReadFile("testdata/easyride_rides.eml")
	if err != nil {
		t.Fatal(err)
	}
	journeys, err := ParseAll(raw, "easyride_rides.eml")
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]string{{"St. Gallen", "Herisau"}, {"Herisau, Bahnhof", "Herisau, Obstmarkt"}, {"Herisau", "St. Gallen"}}
	if len(journeys) != len(want) {
		t.Fatalf("journey count: got %d, want %d", len(journeys), len(want))
	}
	var total int64
	for index, journey := range journeys {
		assertEqual(t, "origin", journey.OriginName, want[index][0])
		assertEqual(t, "destination", journey.DestinationName, want[index][1])
		assertEqual(t, "journey date", journey.JourneyDate, "2027-03-14")
		assertEqual(t, "class", journey.TravelClass, "2. Klasse")
		assertEqual(t, "evidence", journey.EvidenceType, "observed")
		assertEqual(t, "occurrence", journey.OccurrenceStatus, "confirmed")
		assertEqual(t, "coverage", journey.Coverage, model.CoverageRoute)
		// The receipt does not say which ticket started with which ride,
		// so no ride claims recorded times.
		assertEqual(t, "time source", journey.TimeSource, "validity_window")
		assertEqual(t, "valid from", journey.ValidFrom, "2027-03-14T00:00:00+01:00")
		assertEqual(t, "valid to", journey.ValidTo, "2027-03-15T05:00:00+01:00")
		assertEqual(t, "fare product", journey.FareProduct, "Ostwind Tageskarte + Ostwind Einzelbillett")
		assertEqual(t, "fare reduction", journey.FareReduction, "2. Klasse, Halbtax-Abo")
		assertEqual(t, "order", journey.OrderNumber, "100000000002")
		assertEqual(t, "message ID", journey.MessageID, fmt.Sprintf("<synthetic-easyride-rides@example.test>#ticket-%d", index+1))
		total += journey.PriceCents
		assertNoPersonalData(t, journey, "Test Person")
	}
	if journeys[0].PriceCents != 1120 || total != 1120 {
		t.Fatalf("prices: first ride %d, total %d; want the charged CHF 11.20 once, on the first ride", journeys[0].PriceCents, total)
	}
}

func TestRejectsUnsupportedEmail(t *testing.T) {
	raw := []byte("Subject: Unrelated receipt\n\nNothing to parse")
	if _, err := Parse(raw, "other.eml"); err == nil {
		t.Fatal("expected unsupported email error")
	}
}

func TestParseOnlinePurchaseReceipt(t *testing.T) {
	raw, err := os.ReadFile("testdata/online_purchase.eml")
	if err != nil {
		t.Fatal(err)
	}
	journey, err := Parse(raw, "online_purchase.eml")
	if err != nil {
		t.Fatal(err)
	}

	assertEqual(t, "origin", journey.OriginName, "Lauterbrunnen")
	assertEqual(t, "destination", journey.DestinationName, "Mürren")
	assertEqual(t, "journey date", journey.JourneyDate, "2026-06-14")
	assertEqual(t, "valid from", journey.ValidFrom, "2026-06-14T00:00:00+02:00")
	assertEqual(t, "valid to", journey.ValidTo, "2026-06-15T05:00:00+02:00")
	assertEqual(t, "fare product", journey.FareProduct, "Streckenbillett")
	assertEqual(t, "fare detail", journey.FareDetail, "einfache Fahrt")
	assertEqual(t, "fare reduction", journey.FareReduction, "GA 2. Klasse")
	assertEqual(t, "travel class", journey.TravelClass, "2. Klasse")
	assertEqual(t, "order number", journey.OrderNumber, "2468013579")
	assertEqual(t, "reference number", journey.ReferenceNumber, "9876543210")
	assertEqual(t, "message ID", journey.MessageID, "<sanitized-online-purchase@example.test>")
	if journey.PriceCents != 2340 {
		t.Fatalf("price: got %d, want 2340", journey.PriceCents)
	}
}

func TestParseAllOnlinePurchaseTickets(t *testing.T) {
	raw, err := os.ReadFile("testdata/online_purchase.eml")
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
		"1. Klasse, einfache Fahrt, Halbtax-Abo",
		"CHF 28.50",
		"Gültig:",
		"03.08.2026 00:00 -",
		"04.08.2026 05:00",
		"Referenz-Nr.:",
		"1122334455",
		"Bestell-Nr.:",
		"2468013579",
		"[Ende Abschnitt 3]",
		"++ Abschnitt 4:",
	}, "\n")
	raw = []byte(strings.Replace(string(raw), "++ Abschnitt 3:\n", secondTicket+"\n", 1))

	journeys, err := ParseAll(raw, "two_tickets.eml")
	if err != nil {
		t.Fatal(err)
	}
	if len(journeys) != 2 {
		t.Fatalf("journey count: got %d, want 2", len(journeys))
	}
	assertEqual(t, "second origin", journeys[1].OriginName, "Interlaken Ost")
	assertEqual(t, "second destination", journeys[1].DestinationName, "Bern")
	if journeys[0].SourceHash == journeys[1].SourceHash {
		t.Fatal("tickets from the same email have the same source hash")
	}
	if journeys[0].MessageID == journeys[1].MessageID {
		t.Fatal("tickets from the same email have the same message ID")
	}
}

func assertEqual(t *testing.T, name, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %q, want %q", name, got, want)
	}
}

// onlinePurchase builds an "Ihr Online-Kauf bei der SBB" message with one
// section per ticket, in the layout of the real receipts. Every name, date,
// station and amount in the tests below is invented.
func onlinePurchase(tickets ...[]string) []byte {
	lines := []string{
		"From: SBB <noreply@example.test>",
		"To: traveller@example.test",
		"Subject: Ihr Online-Kauf bei der SBB",
		"Message-ID: <synthetic-online-purchase@example.test>",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Transfer-Encoding: 8bit",
		"",
		"+++ Ihr Online-Kauf bei der SBB",
		"++ Abschnitt 1:",
		"Vielen Dank für Ihren Einkauf. Nachfolgend finden Sie Ihr(e) Billett(e):",
	}
	for index, ticket := range tickets {
		section := index + 2
		lines = append(lines, fmt.Sprintf("++ Abschnitt %d: Billett %d", section, index+1))
		lines = append(lines, ticket...)
		lines = append(lines, "Referenz-Nr.:", fmt.Sprintf("50000000%02d", index), "Bestell-Nr.:", "7000000001",
			fmt.Sprintf("[Ende Abschnitt %d]", section))
	}
	lines = append(lines, fmt.Sprintf("++ Abschnitt %d:", len(tickets)+2), "Wir wünschen Ihnen eine gute Reise.",
		"[Ende Ihr Online-Kauf bei der SBB]")
	return []byte(strings.Join(lines, "\n"))
}

func TestParseOnlineTicketWithViaKeepsOriginAndDestination(t *testing.T) {
	raw := onlinePurchase([]string{
		"Erika Muster",
		"03.03.1985",
		"Sparbillett",
		"Lausanne",
		"via Montreux - Visp - Brig",
		"Zermatt",
		"2. Klasse, einfache Fahrt, Halbtax-Abo",
		"CHF 31.20",
		"Gültig:",
		"18.10.2026 00:00 -",
		"19.10.2026 05:00",
	})
	journey, err := Parse(raw, "via.eml")
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, "origin", journey.OriginName, "Lausanne")
	assertEqual(t, "destination", journey.DestinationName, "Zermatt")
	assertEqual(t, "via", strings.Join(journey.Via, "|"), "Montreux|Visp|Brig")
	assertEqual(t, "fare product", journey.FareProduct, "Sparbillett")
	assertEqual(t, "coverage", journey.Coverage, model.CoverageRoute)
	assertEqual(t, "route status", journey.RouteStatus, "pending")
	assertEqual(t, "travel class", journey.TravelClass, "2. Klasse")
	assertEqual(t, "fare detail", journey.FareDetail, "einfache Fahrt")
	assertEqual(t, "fare reduction", journey.FareReduction, "Halbtax-Abo")
	assertNoPersonalData(t, journey, "Erika Muster", "03.03.1985", "1985")
}

func TestParseOnlineDayPassHasNoRoute(t *testing.T) {
	for _, product := range []string{"Tageskarte zum Halbtax", "Spartageskarte", "Gemeinde-Tageskarte"} {
		t.Run(product, func(t *testing.T) {
			raw := onlinePurchase([]string{
				"Erika Muster",
				"03.03.1985",
				product,
				"2. Klasse, Reduziert 1/2",
				"CHF 52.00",
				"Gültig:",
				"21.03.2027 00:00 -",
				"22.03.2027 05:00",
			})
			journey, err := Parse(raw, "daypass.eml")
			if err != nil {
				t.Fatal(err)
			}
			assertEqual(t, "coverage", journey.Coverage, model.CoverageNetwork)
			assertEqual(t, "origin", journey.OriginName, "")
			assertEqual(t, "destination", journey.DestinationName, "")
			assertEqual(t, "fare product", journey.FareProduct, product)
			assertEqual(t, "route status", journey.RouteStatus, model.RouteNotApplicable)
			assertEqual(t, "evidence", journey.EvidenceType, "ticket")
			assertEqual(t, "journey date", journey.JourneyDate, "2027-03-21")
			if journey.PriceCents != 5200 {
				t.Fatalf("price: got %d, want 5200 so the pass counts towards spend", journey.PriceCents)
			}
			if len(journey.Via) != 0 {
				t.Fatalf("via: got %q", journey.Via)
			}
			assertNoPersonalData(t, journey, "Erika Muster", "03.03.1985", "1985")
		})
	}
}

func TestParseOnlineTicketBoundToTrain(t *testing.T) {
	raw := onlinePurchase([]string{
		"Erika Muster",
		"03.03.1985",
		"Sparbillett",
		"Chur",
		"St. Gallen",
		"2. Klasse, einfache Fahrt, Halbtax-Abo",
		"CHF 14.80",
		"Gültig:",
		"Nur gültig für: IR9999",
		"Chur ab 05.02.2027 07:10",
		"St. Gallen an 05.02.2027 09:40",
		"Spezielle Konditionen: Der Fahrausweis ist nicht erstattbar.",
	})
	journey, err := Parse(raw, "train.eml")
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, "valid from", journey.ValidFrom, "2027-02-05T07:10:00+01:00")
	assertEqual(t, "valid to", journey.ValidTo, "2027-02-05T09:40:00+01:00")
	assertEqual(t, "origin", journey.OriginName, "Chur")
	assertEqual(t, "destination", journey.DestinationName, "St. Gallen")
}

// bicycleOrder is the order a traveller with a bicycle places: a reservation
// for the bicycle's place on the train, the traveller's ticket and the
// bicycle's ticket, in the order the email lists them.
func bicycleOrder(withTraveller bool) []byte {
	tickets := [][]string{{
		"Erika Muster",
		"03.03.1985",
		"Reservation",
		"Veloplatzreservierung",
		"IC 9876",
		"Biel/Bienne",
		"Yverdon-les-Bains",
		"Wagen 4",
		"Platz 21 Velohaken unten",
		"Veloplatz",
		"CHF 2.00",
		"Gültig:",
		"11.04.2027 08:12 -",
		"11.04.2027 09:20",
	}}
	if withTraveller {
		tickets = append(tickets, []string{
			"Erika Muster",
			"03.03.1985",
			"Streckenbillett",
			"Biel/Bienne",
			"via Neuchâtel",
			"Yverdon-les-Bains",
			"2. Klasse, einfache Fahrt, Reduziert 1/2",
			"CHF 12.60",
			"Gültig:",
			"11.04.2027 00:00 -",
			"12.04.2027 05:00",
		})
	}
	tickets = append(tickets, []string{
		"Erika Muster",
		"03.03.1985",
		"Streckenbillett",
		"Biel/Bienne",
		"via Neuchâtel",
		"Yverdon-les-Bains",
		"einfache Fahrt, Velo",
		"CHF 12.60",
		"Gültig:",
		"11.04.2027 00:00 -",
		"12.04.2027 05:00",
	})
	return onlinePurchase(tickets...)
}

func TestParseOnlineBicycleAndReservationGoWithTheTravellersTicket(t *testing.T) {
	journeys, err := ParseAll(bicycleOrder(true), "bicycle.eml")
	if err != nil {
		t.Fatal(err)
	}
	if len(journeys) != 3 {
		t.Fatalf("journey count: got %d, want 3", len(journeys))
	}
	reservation, traveller, bicycle := journeys[0], journeys[1], journeys[2]

	assertEqual(t, "traveller coverage", traveller.Coverage, model.CoverageRoute)
	assertEqual(t, "traveller route status", traveller.RouteStatus, "pending")
	assertEqual(t, "traveller via", strings.Join(traveller.Via, "|"), "Neuchâtel")

	// Neither the bicycle nor its place is a second trip.
	for _, supplement := range []model.Journey{reservation, bicycle} {
		assertEqual(t, "supplement coverage", supplement.Coverage, model.CoverageSupplement)
		assertEqual(t, "supplement route status", supplement.RouteStatus, model.RouteNotApplicable)
		assertEqual(t, "supplement origin", supplement.OriginName, "Biel/Bienne")
		assertEqual(t, "supplement destination", supplement.DestinationName, "Yverdon-les-Bains")
	}
	assertEqual(t, "bicycle class", bicycle.TravelClass, "")
	assertEqual(t, "bicycle detail", bicycle.FareDetail, "einfache Fahrt")
	assertEqual(t, "bicycle reduction", bicycle.FareReduction, "Velo")
	assertEqual(t, "reservation product", reservation.FareProduct, "Veloplatzreservierung")
	assertEqual(t, "reservation detail", reservation.FareDetail, "IC 9876, Wagen 4, Platz 21 Velohaken unten")
	assertEqual(t, "reservation valid from", reservation.ValidFrom, "2027-04-11T08:12:00+02:00")
	if reservation.PriceCents+traveller.PriceCents+bicycle.PriceCents != 2720 {
		t.Fatal("every ticket of the order counts in spend")
	}
	for _, journey := range journeys {
		assertNoPersonalData(t, journey, "Erika Muster", "03.03.1985", "1985")
	}
}

func TestParseOnlineBicycleWithoutTravellersTicketKeepsOneTrip(t *testing.T) {
	// The traveller rides on a pass: the bicycle ticket is the only sign
	// of the trip, so it stands for it, and the reservation goes with it.
	journeys, err := ParseAll(bicycleOrder(false), "bicycle.eml")
	if err != nil {
		t.Fatal(err)
	}
	if len(journeys) != 2 {
		t.Fatalf("journey count: got %d, want 2", len(journeys))
	}
	assertEqual(t, "reservation coverage", journeys[0].Coverage, model.CoverageSupplement)
	assertEqual(t, "bicycle coverage", journeys[1].Coverage, model.CoverageRoute)
	assertEqual(t, "bicycle route status", journeys[1].RouteStatus, "pending")

	// Two bicycles on one trip are one trip.
	second := onlinePurchase(
		[]string{"Erika Muster", "03.03.1985", "Streckenbillett", "Lyss", "Biel/Bienne", "einfache Fahrt, Velo", "CHF 5.40", "Gültig:", "18.04.2027 00:00 -", "19.04.2027 05:00"},
		[]string{"Erika Muster", "03.03.1985", "Streckenbillett", "Lyss", "Biel/Bienne", "einfache Fahrt, Velo", "CHF 5.40", "Gültig:", "18.04.2027 00:00 -", "19.04.2027 05:00"},
	)
	journeys, err = ParseAll(second, "bicycles.eml")
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, "first bicycle", journeys[0].Coverage, model.CoverageRoute)
	assertEqual(t, "second bicycle", journeys[1].Coverage, model.CoverageSupplement)
}

func TestParseOnlineZoneTicketKeepsTheChosenRoute(t *testing.T) {
	raw := onlinePurchase([]string{
		"Erika Muster",
		"03.03.1985",
		"Libero Tageskarte",
		"Zonen 100 101 110 300",
		"Ihre Wahl:",
		"Biel/Bienne",
		"via Lyss",
		"Zollikofen",
		"2. Klasse, Reduziert 1/2",
		"CHF 16.20",
		"Gültig:",
		"25.04.2027 00:00 -",
		"26.04.2027 05:00",
	})
	journey, err := Parse(raw, "zones.eml")
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, "product", journey.FareProduct, "Libero Tageskarte")
	assertEqual(t, "detail", journey.FareDetail, "Zonen 100 101 110 300")
	assertEqual(t, "origin", journey.OriginName, "Biel/Bienne")
	assertEqual(t, "via", strings.Join(journey.Via, "|"), "Lyss")
	assertEqual(t, "destination", journey.DestinationName, "Zollikofen")
	// The zones were priced for this route, so the day pass keeps it.
	assertEqual(t, "coverage", journey.Coverage, model.CoverageRoute)
}

func TestParseOnlineSubscriptionOrderHasNoTicket(t *testing.T) {
	raw := []byte(strings.Join([]string{
		"From: SBB <noreply@example.test>",
		"Subject: Ihr Online-Kauf bei der SBB",
		"Content-Type: text/plain; charset=UTF-8",
		"",
		"+++ Ihr Online-Kauf bei der SBB",
		"++ Abschnitt 1: Editorial",
		"Vielen Dank für Ihren Einkauf. Nachfolgend finden Sie Informationen zu Ihrer Bestellung:",
		"Kaufdatum: 02.01.2027 10:00:00",
		"Bestell-Nr.: 7000000009",
		"Halbtax",
		"Erika Muster",
		"05.01.2027 - 04.01.2028",
		"CHF 190.00",
		"[Ende Abschnitt 1]",
	}, "\n"))
	if _, err := ParseAll(raw, "subscription.eml"); !errors.Is(err, ErrNoTicket) {
		t.Fatalf("got %v, want ErrNoTicket", err)
	}
}

func TestParseOnlineTicketFailsOnUnknownLayout(t *testing.T) {
	// One station where a route needs two: fail visibly instead of guessing.
	raw := onlinePurchase([]string{
		"Erika Muster",
		"03.03.1985",
		"Streckenbillett",
		"Burgdorf",
		"2. Klasse, einfache Fahrt",
		"CHF 8.00",
		"Gültig:",
		"01.05.2027 00:00 -",
		"02.05.2027 05:00",
	})
	if _, err := Parse(raw, "broken.eml"); err == nil {
		t.Fatal("a ticket with a single station line parsed")
	}
}

func TestSplitViaDropsModeMarkers(t *testing.T) {
	got := SplitVia("via Thun - Spiez - BUS - Aeschi b. Spiez, Dorf - BUS")
	assertEqual(t, "via", strings.Join(got, "|"), "Thun|Spiez|Aeschi b. Spiez, Dorf")
}

func TestStationNamesRejectDatesAndReceiptLines(t *testing.T) {
	for _, value := range []string{"03.03.1985", "3.3.85", "1985-03-03", "via Gampel AG", "CHF 12.00", "Wagen 3", "Platz 88 Velohaken oben", "123456", ""} {
		if model.ValidateStationName(value) == nil {
			t.Errorf("%q accepted as a station name", value)
		}
	}
	for _, value := range []string{"Zürich HB", "Biel/Bienne", "St. Gallen", "Aeschi b. Spiez, Dorf", "Genève-Aéroport"} {
		if err := model.ValidateStationName(value); err != nil {
			t.Errorf("%q rejected: %v", value, err)
		}
	}
}

func assertNoPersonalData(t *testing.T, journey model.Journey, values ...string) {
	t.Helper()
	encoded, err := json.Marshal(journey)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range values {
		if strings.Contains(string(encoded), value) {
			t.Fatalf("journey holds personal data %q: %s", value, encoded)
		}
	}
}
