package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"billett/internal/model"
)

// summerWindowBody is the router's refusal of a summer date while it has
// the winter timetable loaded, in the shape of productionWindowBody.
var summerWindowBody = strings.ReplaceAll(productionWindowBody, "2026-11-29 09:08", "2026-07-12 10:00")

const emptyAnswer = `{"connections":[],"from":{"name":"Alpnachstad"},"to":{"name":"Pilatus Kulm"}}`

const summerLocations = `{"stations":[
  {"name":"Alpnachstad","icon":"train","coordinate":{"x":46.955043,"y":8.27785}},
  {"name":"Alpnachstad, Bahnhof","icon":"bus","coordinate":{"x":46.955202,"y":8.277733}},
  {"name":"Pilatus Kulm","icon":"cableway","coordinate":{"x":46.979429,"y":8.255949}}
]}`

// A summer-only mountain railway, looked up while the router has the winter
// timetable: the journey's date is outside the window, and no date inside it
// has a trip.
func summerJourney() model.Journey {
	return model.Journey{
		ID: "summer", OriginName: "Alpnachstad", DestinationName: "Pilatus Kulm",
		ValidFrom: "2026-07-12T00:00:00+02:00", ValidTo: "2026-07-13T05:00:00+02:00",
		TimeSource: "validity_window", Coverage: model.CoverageRoute,
	}
}

func TestMatcherDrawsSeasonalLineFromStationCoordinates(t *testing.T) {
	var connectionDates []string
	var located []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(request.URL.Path, "/locations"):
			located = append(located, request.URL.Query().Get("query"))
			return jsonResponse(request, http.StatusOK, summerLocations), nil
		case strings.HasSuffix(request.URL.Path, "/connections"):
			connectionDates = append(connectionDates, request.URL.Query().Get("date"))
			if len(connectionDates) == 1 {
				return jsonResponse(request, http.StatusBadRequest, summerWindowBody), nil
			}
			return jsonResponse(request, http.StatusOK, emptyAnswer), nil
		default:
			return jsonResponse(request, http.StatusOK, `{"elements":[{"type":"way","id":1,"nodes":[1,2,3],
				"tags":{"railway":"narrow_gauge","rack":"yes"},
				"geometry":[{"lat":46.9551,"lon":8.2778},{"lat":46.9670,"lon":8.2700},{"lat":46.9794,"lon":8.2560}]}]}`), nil
		}
	})}
	matcher := NewMatcher("")
	matcher.Client = client
	matcher.OverpassURL = "https://overpass.test/interpreter"
	matcher.Now = fixedClock("2026-12-11T09:00:00+01:00")

	update, err := matcher.Match(context.Background(), summerJourney())
	if err != nil {
		t.Fatal(err)
	}
	// The journey's date, then the usable Sunday nearest July: early
	// December, as the router has no trips beyond February loaded. Only one
	// such date: another winter date would find a winter detour or nothing.
	if strings.Join(connectionDates, ",") != "2026-07-12,2026-12-06" {
		t.Fatalf("connection lookups: %q", connectionDates)
	}
	if strings.Join(located, ",") != "Alpnachstad,Pilatus Kulm" {
		t.Fatalf("located: %q", located)
	}
	if update.Status != "estimated" || !update.TimeEstimated || update.Confidence > 0.3 {
		t.Fatalf("update: status %q, time estimated %v, confidence %v", update.Status, update.TimeEstimated, update.Confidence)
	}
	for _, want := range []string{"no trip between these stations on 2026-12-06", "another season", "tracks"} {
		if !strings.Contains(update.Summary, want) {
			t.Fatalf("summary %q does not mention %q", update.Summary, want)
		}
	}
	var collection featureCollection
	if err := json.Unmarshal(update.GeoJSON, &collection); err != nil {
		t.Fatal(err)
	}
	if len(collection.Features) != 1 || collection.Features[0].Properties["source"] != "OpenStreetMap track routing between station coordinates" {
		t.Fatalf("geometry: %s", update.GeoJSON)
	}
}

func TestMatcherFallsBackToStraightLineAndSaysSo(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(request.URL.Path, "/locations"):
			return jsonResponse(request, http.StatusOK, summerLocations), nil
		case strings.Contains(request.URL.RawQuery, "date=2026-07-12"):
			return jsonResponse(request, http.StatusBadRequest, summerWindowBody), nil
		default:
			return jsonResponse(request, http.StatusOK, emptyAnswer), nil
		}
	})}
	matcher := NewMatcher("")
	matcher.Client = client
	matcher.OverpassURL = ""
	matcher.Now = fixedClock("2026-12-11T09:00:00+01:00")
	update, err := matcher.Match(context.Background(), summerJourney())
	if err != nil {
		t.Fatal(err)
	}
	if update.Status != "estimated" || update.Confidence > 0.1 || !strings.Contains(update.Summary, "straight line") {
		t.Fatalf("update: %q %v %q", update.Status, update.Confidence, update.Summary)
	}
}

func TestMatcherExplainsSeasonalFailureWhenStationsAreUnknown(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(request.URL.Path, "/locations"):
			// Only near matches: drawing to one would be a guess.
			return jsonResponse(request, http.StatusOK, `{"stations":[{"name":"Alpnachstad, Bahnhof","icon":"bus","coordinate":{"x":46.955202,"y":8.277733}}]}`), nil
		case strings.Contains(request.URL.RawQuery, "date=2026-07-12"):
			return jsonResponse(request, http.StatusBadRequest, summerWindowBody), nil
		default:
			return jsonResponse(request, http.StatusOK, emptyAnswer), nil
		}
	})}
	matcher := NewMatcher("")
	matcher.Client = client
	matcher.Now = fixedClock("2026-12-11T09:00:00+01:00")
	_, err := matcher.Match(context.Background(), summerJourney())
	if !errors.Is(err, errNoServiceInLoadedTimetable) {
		t.Fatalf("got %v, want errNoServiceInLoadedTimetable", err)
	}
	reason := DescribeFailure(err.Error())
	if !strings.Contains(reason, "another season") {
		t.Fatalf("failure reason %q does not say why", reason)
	}
}

func TestSeasonalReferencePicksTheNearestSeasonInTheWindow(t *testing.T) {
	window := parseTimetableWindowError("400 Bad Request", productionWindowBody)
	zurich, _ := time.LoadLocation("Europe/Zurich")
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, zurich)
	cases := map[string]string{
		// Summer: the usable dates end in February, so early December is
		// nearer in the year.
		"2026-08-01 10:00": "2026-12-05 10:00 Sat",
		// Last February: this February, as far as the router's horizon.
		"2026-02-10 07:15": "2027-02-09 07:15 Tue",
		"2026-01-20 07:15": "2027-01-19 07:15 Tue",
		// Early autumn: nearer the window's start.
		"2026-10-20 18:00": "2026-12-08 18:00 Tue",
	}
	for original, want := range cases {
		start, err := time.ParseInLocation("2006-01-02 15:04", original, zurich)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := seasonalReference(start, now, window)
		if !ok || got.Format("2006-01-02 15:04 Mon") != want {
			t.Errorf("seasonalReference(%s) = %s, %v; want %s", original, got.Format("2006-01-02 15:04 Mon"), ok, want)
		}
	}
	if _, ok := seasonalReference(now, now, errNoCandidates); ok {
		t.Fatal("a reference without a window")
	}
}

func TestMatcherAsksForViaStationsAndRetriesWithoutThem(t *testing.T) {
	var queries []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		queries = append(queries, strings.Join(query["via[]"], "|"))
		if len(query["via[]"]) > 0 {
			// The router knows no station by one of the names.
			return jsonResponse(request, http.StatusOK, `{"connections":[],"from":null,"to":null}`), nil
		}
		return jsonResponse(request, http.StatusOK, walkAndS23("2026-12-15T10:12:00+01:00")), nil
	})}
	matcher := NewMatcher("")
	matcher.Client = client
	matcher.OSRMURL = ""
	matcher.OverpassURL = ""
	matcher.Now = fixedClock("2026-12-11T09:00:00+01:00")
	_, err := matcher.Match(context.Background(), model.Journey{
		OriginName: "Spiez", DestinationName: "Interlaken Ost", Via: []string{"Leissigen", "Därligen Nord"},
		ValidFrom: "2026-12-15T10:08:00+01:00", ValidTo: "2026-12-15T11:08:00+01:00", TimeSource: "recorded",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(queries, ",") != "Leissigen|Därligen Nord," {
		t.Fatalf("via queries: %q, want the vias, then none", queries)
	}
}

func TestMatcherRefusesTicketWithoutRoute(t *testing.T) {
	matcher := NewMatcher("")
	matcher.Client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		t.Fatalf("a day pass reached %s", request.URL)
		return nil, nil
	})}
	_, err := matcher.Match(context.Background(), model.Journey{Coverage: model.CoverageNetwork})
	if !errors.Is(err, errNoFixedRoute) {
		t.Fatalf("got %v", err)
	}
}

func TestViaStationsKeepsTheEndsWithinTheRouterLimit(t *testing.T) {
	cases := map[string][]string{
		"":             nil,
		"Wohlen":       {"Wohlen"},
		"Wohlen|Aarau": {"Wohlen", "Aarau"},
		"Wohlen|Brugg": {"Wohlen", "Aarau", "Lenzburg", "Brugg"},
	}
	for want, via := range cases {
		if got := strings.Join(viaStations(via), "|"); got != want {
			t.Errorf("viaStations(%q) = %q, want %q", via, got, want)
		}
	}
}
