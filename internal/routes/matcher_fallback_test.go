package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"billett/internal/model"
)

// productionWindowBody is the transport API's answer, verbatim, for most
// October and November 2026 journeys after the December 2026 timetable change.
const productionWindowBody = `{"errors":[{"message":"The router answered 400: {\"error\":\"query time 2026-11-29 09:08 is outside of loaded timetable window [2026-12-03 00:00, 2027-05-03 00:00[\"}"}]}`

func fixedClock(value string) func() time.Time {
	instant, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return func() time.Time { return instant }
}

func jsonResponse(request *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    request,
	}
}

// walkAndS23 answers like the transport API for Sierre, Bahnhof to Leuk: a walk
// to Sierre, then an S 23, departing at each of the given RFC3339 times.
func walkAndS23(departures ...string) string {
	items := make([]string, 0, len(departures))
	for _, departure := range departures {
		start, err := time.Parse(time.RFC3339, departure)
		if err != nil {
			panic(err)
		}
		train := start.Add(6 * time.Minute).Format(time.RFC3339)
		arrival := start.Add(41 * time.Minute).Format(time.RFC3339)
		items = append(items, fmt.Sprintf(`{
  "from": {"departure": %[1]q, "station": {"name": "Sierre, Bahnhof", "coordinate": {"x": 46.2920, "y": 7.5350}}},
  "to": {"arrival": %[3]q, "station": {"name": "Leuk", "coordinate": {"x": 46.3166, "y": 7.6366}}},
  "sections": [{
    "journey": null,
    "departure": {"departure": %[1]q, "station": {"name": "Sierre, Bahnhof", "coordinate": {"x": 46.2920, "y": 7.5350}}},
    "arrival": {"arrival": %[2]q, "station": {"name": "Sierre", "coordinate": {"x": 46.2925, "y": 7.5355}}}
  }, {
    "journey": {"name": "S 23", "category": "S", "number": "23", "passList": []},
    "departure": {"departure": %[2]q, "station": {"name": "Sierre", "coordinate": {"x": 46.2925, "y": 7.5355}}},
    "arrival": {"arrival": %[3]q, "station": {"name": "Leuk", "coordinate": {"x": 46.3166, "y": 7.6366}}}
  }]
}`, departure, train, arrival))
	}
	return `{"connections":[` + strings.Join(items, ",") + `],"from":{"name":"Sierre, Bahnhof"},"to":{"name":"Leuk"}}`
}

func TestMatcherFallsBackWhenTimetableWindowExcludesRecentDate(t *testing.T) {
	var requested []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		requested = append(requested, query.Get("date")+" "+query.Get("time"))
		if len(requested) == 1 {
			return jsonResponse(request, http.StatusBadRequest, productionWindowBody), nil
		}
		return jsonResponse(request, http.StatusOK, walkAndS23("2026-12-06T10:12:00+01:00", "2026-12-06T10:42:00+01:00")), nil
	})}
	matcher := NewMatcher("")
	matcher.Client = client
	matcher.OSRMURL = ""
	matcher.OverpassURL = ""
	// Twelve days old: younger than the three months that used to be the
	// only reason to fall back.
	matcher.Now = fixedClock("2026-12-11T09:00:00+01:00")
	update, err := matcher.Match(context.Background(), model.Journey{
		ID: "recent", OriginName: "Sierre, Bahnhof", DestinationName: "Leuk",
		ValidFrom: "2026-11-29T10:08:00+01:00", ValidTo: "2026-11-29T10:58:00+01:00",
		TimeSource: "recorded",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 2026-11-29 is a Sunday; the nearest Sunday to it in the loaded window,
	// a day inside its start, is 6 December.
	if len(requested) != 2 || requested[1] != "2026-12-06 10:08" {
		t.Fatalf("requests: got %q, want the journey date, then 2026-12-06 10:08", requested)
	}
	if update.Status != "estimated" || !update.TimeEstimated {
		t.Fatalf("status: got %q, time estimated %v", update.Status, update.TimeEstimated)
	}
	if update.DataVersion != "current-timetable:2026-12-06" {
		t.Fatalf("data version: got %q", update.DataVersion)
	}
	if !strings.Contains(update.Summary, "not published") {
		t.Fatalf("summary does not say the timetable is unpublished: %q", update.Summary)
	}
}

func TestMatcherFallsBackForDateAfterTimetableWindow(t *testing.T) {
	var requested []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		requested = append(requested, query.Get("date")+" "+query.Get("time"))
		if len(requested) == 1 {
			body := strings.ReplaceAll(productionWindowBody, "2026-11-29 09:08", "2027-06-01 06:30")
			return jsonResponse(request, http.StatusBadRequest, body), nil
		}
		return jsonResponse(request, http.StatusOK, walkAndS23("2027-02-09T08:31:00+01:00")), nil
	})}
	matcher := NewMatcher("")
	matcher.Client = client
	matcher.OSRMURL = ""
	matcher.OverpassURL = ""
	matcher.Now = fixedClock("2026-12-11T09:00:00+01:00")
	update, err := matcher.Match(context.Background(), model.Journey{
		ID: "future", OriginName: "Sierre, Bahnhof", DestinationName: "Leuk",
		ValidFrom: "2027-06-01T08:30:00+02:00", ValidTo: "2027-06-01T09:30:00+02:00",
		TimeSource: "recorded",
	})
	if err != nil {
		t.Fatal(err)
	}
	// June is nearer the last usable date, sixty days ahead, than the
	// window's start.
	if len(requested) != 2 || requested[1] != "2027-02-09 08:30" {
		t.Fatalf("requests: got %q, want the journey date, then Tuesday 2027-02-09 08:30", requested)
	}
	if update.Status != "estimated" {
		t.Fatalf("status: got %q", update.Status)
	}
}

func TestFallbackReferenceStaysInsideTimetableWindow(t *testing.T) {
	window := parseTimetableWindowError("400 Bad Request", productionWindowBody)
	if window.WindowStart.IsZero() {
		t.Fatal("window was not parsed from the production body")
	}
	if got := window.WindowStart.Format(time.RFC3339); got != "2026-12-03T00:00:00Z" {
		t.Fatalf("window start: got %s", got)
	}
	if got := window.QueryTime.Format(time.RFC3339); got != "2026-11-29T09:08:00Z" {
		t.Fatalf("query time: got %s", got)
	}
	zurich, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	original := time.Date(2027, 6, 1, 8, 30, 0, 0, zurich)
	// A week before the window ends, a week ahead is already past it.
	now := time.Date(2027, 4, 28, 12, 0, 0, 0, zurich)
	reference := fallbackReference(original, now, window)
	if got := reference.Format("2006-01-02 15:04 Mon"); got != "2026-12-08 08:30 Tue" {
		t.Fatalf("reference: got %s, want the first Tuesday after the window's first day", got)
	}

	malformed := parseTimetableWindowError("400 Bad Request", `{"error":"outside of loaded timetable window, details changed"}`)
	if !malformed.WindowStart.IsZero() {
		t.Fatal("a message without a window parsed as one")
	}
	if got := fallbackReference(original, now, malformed); !got.Equal(currentTimetableReference(original, now)) {
		t.Fatalf("without a window the reference should be a week ahead: got %s", got)
	}
}

// The ticket below showed "walk · S 23 · 04:59–05:40" in production: on
// 2026-12-03, the first day of the loaded timetable, the router answered with
// the next morning's trains, and the matcher took the first of them.
func TestMatcherRejectsConnectionsOutsideTicketWindow(t *testing.T) {
	var requested []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		requested = append(requested, query.Get("date")+" "+query.Get("time"))
		if len(requested) == 1 {
			return jsonResponse(request, http.StatusOK, walkAndS23(
				"2026-12-04T04:59:00+01:00", "2026-12-04T05:19:00+01:00", "2026-12-04T05:34:00+01:00",
			)), nil
		}
		return jsonResponse(request, http.StatusOK, walkAndS23("2026-12-24T20:41:00+01:00", "2026-12-24T21:11:00+01:00")), nil
	})}
	matcher := NewMatcher("")
	matcher.Client = client
	matcher.OSRMURL = ""
	matcher.OverpassURL = ""
	matcher.Now = fixedClock("2026-12-11T09:00:00+01:00")
	update, err := matcher.Match(context.Background(), model.Journey{
		ID: "a-welle", OriginName: "Sierre, Bahnhof", DestinationName: "Leuk",
		ValidFrom: "2026-12-03T20:37:00+01:00", ValidTo: "2026-12-03T22:37:00+01:00",
		TimeSource: "validity_window",
	})
	if err != nil {
		t.Fatal(err)
	}
	// A two-hour evening ticket is looked up at its start, not at noon.
	if requested[0] != "2026-12-03 20:37" {
		t.Fatalf("first lookup: got %q, want 2026-12-03 20:37", requested[0])
	}
	if len(requested) != 2 || requested[1] != "2026-12-24 20:37" {
		t.Fatalf("requests: got %q, want a fallback to Thursday 2026-12-24 20:37", requested)
	}
	if update.Status != "estimated" {
		t.Fatalf("status: got %q, want estimated", update.Status)
	}
	if strings.Contains(update.Summary, "04:59") {
		t.Fatalf("summary still shows the next morning's train: %q", update.Summary)
	}
}

func TestSelectConnectionRejectsNextDayCandidates(t *testing.T) {
	var payload struct {
		Connections []connection `json:"connections"`
	}
	if err := json.Unmarshal([]byte(walkAndS23("2026-12-04T04:59:00+01:00", "2026-12-04T05:19:00+01:00")), &payload); err != nil {
		t.Fatal(err)
	}
	zurich, _ := time.LoadLocation("Europe/Zurich")
	start := time.Date(2026, 12, 3, 20, 37, 0, 0, zurich)
	_, _, _, err := selectConnection(payload.Connections, start, start, start.Add(2*time.Hour))
	if !errors.Is(err, errNoConnectionInWindow) {
		t.Fatalf("got %v, want errNoConnectionInWindow", err)
	}

	selected, _, _, err := selectConnection(payload.Connections, start.Add(8*time.Hour+30*time.Minute), start, start.Add(10*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if selected.From.Departure != "2026-12-04T05:19:00+01:00" {
		t.Fatalf("selected %s, want the departure closest to the reference", selected.From.Departure)
	}
}

func TestEstimatedDepartureKeepsNoonForDayTickets(t *testing.T) {
	zurich, _ := time.LoadLocation("Europe/Zurich")
	dayStart := time.Date(2026, 7, 1, 0, 0, 0, 0, zurich)
	if got := estimatedDeparture(dayStart, dayStart.Add(29*time.Hour)); got.Hour() != 12 {
		t.Fatalf("day ticket: got %s, want noon", got)
	}
	evening := time.Date(2026, 12, 3, 20, 37, 0, 0, zurich)
	if got := estimatedDeparture(evening, evening.Add(2*time.Hour)); !got.Equal(evening) {
		t.Fatalf("evening ticket: got %s, want its start", got)
	}
}

func TestMatcherDoesNotFallBackForUnknownStation(t *testing.T) {
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		return jsonResponse(request, http.StatusOK, `{"connections":[],"from":null,"to":{"name":"Leuk"},"stations":{"from":[],"to":[]}}`), nil
	})}
	matcher := NewMatcher("")
	matcher.Client = client
	matcher.Now = fixedClock("2026-12-11T09:00:00+01:00")
	_, err := matcher.Match(context.Background(), model.Journey{
		OriginName: "Nowhere Platz", DestinationName: "Leuk",
		ValidFrom: "2026-12-08T10:00:00+01:00", ValidTo: "2026-12-08T11:00:00+01:00",
		TimeSource: "recorded",
	})
	if !errors.Is(err, errStationNotFound) || requests != 1 {
		t.Fatalf("got %v after %d request(s), want a station error after one", err, requests)
	}
}
