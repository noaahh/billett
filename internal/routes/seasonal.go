package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"billett/internal/model"
)

// maxViaStations is how many via stations transport.opendata.ch accepts.
// Its documentation says five, but on 2026-12-11 three were refused with
// "Invalid via count (max 2 allowed)".
const maxViaStations = 2

// viaStations keeps the first and last via stations of a longer list: they
// pin where the route leaves the origin's line and joins the destination's,
// and the stations between mostly follow from them.
func viaStations(via []string) []string {
	if len(via) > maxViaStations {
		return []string{via[0], via[len(via)-1]}
	}
	return via
}

// noService tells whether a lookup reached the timetable and found no trip,
// as opposed to failing to ask it.
func noService(err error) bool {
	return errors.Is(err, errNoCandidates) || errors.Is(err, errNoConnectionInWindow)
}

// routerHorizon is how far ahead the router reliably has trips. On
// 2026-12-11 it named its window as 2026-12-03 to 2027-05-03, but Bern to
// Thun had no trip after 2027-03-11, ninety days ahead, and none on any
// later date tried; sixty days stays clear of that edge.
const routerHorizon = 60 * 24 * time.Hour

// seasonalReference picks the date with trips nearest the journey's time of
// year, on the same weekday and at the same time of day: inside the window
// the router named, and before its horizon. A February journey of last year
// is looked up in this February, a summer journey at whichever end of the
// usable dates lies nearer summer. It needs the window from the router's
// refusal.
func seasonalReference(original, now time.Time, cause error) (time.Time, bool) {
	var windowErr *TimetableWindowError
	if !errors.As(cause, &windowErr) || windowErr.WindowStart.IsZero() {
		return time.Time{}, false
	}
	location := original.Location()
	// Stay a day inside the window, as fallbackReference does.
	first := dateOnly(windowErr.WindowStart.AddDate(0, 0, 1), location)
	last := dateOnly(windowErr.WindowEnd.AddDate(0, 0, -2), location)
	if horizon := dateOnly(now.Add(routerHorizon), location); horizon.Before(last) {
		last = horizon
	}
	if last.Before(first) {
		return time.Time{}, false
	}
	inside := func(day time.Time) bool { return !day.Before(first) && !day.After(last) }
	day := dateOnly(original, location)
	for _, years := range []int{1, -1, 2, -2} {
		shifted := day.AddDate(years, 0, 0)
		if !inside(shifted) {
			continue
		}
		// The nearest same weekday, inside the window.
		before := shifted.AddDate(0, 0, -((int(shifted.Weekday()) - int(original.Weekday()) + 7) % 7))
		after := shifted.AddDate(0, 0, (int(original.Weekday())-int(shifted.Weekday())+7)%7)
		pick := before
		if !inside(before) || (inside(after) && after.Sub(shifted) < shifted.Sub(before)) {
			pick = after
		}
		if inside(pick) {
			return atTimeOf(pick, original), true
		}
	}
	// The journey's season is not in the window: use the window's end that
	// lies nearer to it in the year.
	if seasonDistance(day, first) <= seasonDistance(day, last) {
		return sameWeekdayOnOrAfter(original, first), true
	}
	offset := (int(last.Weekday()) - int(original.Weekday()) + 7) % 7
	return atTimeOf(last.AddDate(0, 0, -offset), original), true
}

func dateOnly(value time.Time, location *time.Location) time.Time {
	value = value.In(location)
	return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, location)
}

func atTimeOf(day, original time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), original.Hour(), original.Minute(), 0, 0, original.Location())
}

// seasonDistance is how many days apart two dates are in the year,
// ignoring the year.
func seasonDistance(left, right time.Time) int {
	difference := left.YearDay() - right.YearDay()
	if difference < 0 {
		difference = -difference
	}
	return min(difference, 365-difference)
}

// locatedStation is a station as the transport API's location search names
// it, with the kind of stop its icon shows.
type locatedStation struct {
	name  string
	point []float64
	icon  string
}

// approximateWithoutTimetable draws a route when the timetable has no trip
// to match, as for a seasonal line outside its season. It looks the stations
// up by name, which does not depend on the timetable, and connects them along
// the tracks or roads in OpenStreetMap, or with a straight line when neither
// connects them. The result says which, and is marked estimated: it shows
// where the journey went, not which train ran.
func (m *Matcher) approximateWithoutTimetable(ctx context.Context, journey model.Journey, tried time.Time, progress ProgressFunc) (model.RouteUpdate, error) {
	reportProgress(progress, 40, "Locating the stations without a timetable")
	origin, err := m.locateStation(ctx, journey.OriginName)
	if err != nil {
		return model.RouteUpdate{}, err
	}
	destination, err := m.locateStation(ctx, journey.DestinationName)
	if err != nil {
		return model.RouteUpdate{}, err
	}
	stations := []locatedStation{origin}
	for _, name := range viaStations(journey.Via) {
		// A via station the search does not know exactly is only a hint.
		if via, viaErr := m.locateStation(ctx, name); viaErr == nil {
			stations = append(stations, via)
		}
	}
	stations = append(stations, destination)
	points := make([][]float64, 0, len(stations))
	for _, station := range stations {
		points = append(points, station.point)
	}

	reportProgress(progress, 60, "Tracing the stations on the transport network")
	mode, network := approximationMode(stations)
	var coordinates [][]float64
	var routeErr error
	switch network {
	case "rail", "tram":
		coordinates, _, routeErr = m.fetchOverpassRailRoute(ctx, points, network)
	case "road":
		coordinates, _, routeErr = m.fetchOSRMRoute(ctx, points)
	default:
		routeErr = fmt.Errorf("no open network router for %s stops", mode)
	}
	source := "OpenStreetMap track routing between station coordinates"
	provider := "transport.opendata.ch station coordinates + OpenStreetMap routing"
	confidence := 0.3
	path := "the route follows the tracks between the stations"
	if network == "road" {
		source = "OpenStreetMap road routing between station coordinates"
		path = "the route follows the roads between the stations"
	}
	if routeErr != nil || len(coordinates) < 2 {
		coordinates = points
		source = "straight line between station coordinates"
		provider = "transport.opendata.ch station coordinates"
		confidence = 0.1
		path = "the route is a straight line between the stations, not the line's path"
		mode = ""
	}
	properties := map[string]any{"section": 0, "mode": mode, "line": "", "source": source}
	if routeErr != nil {
		properties["fallbackReason"] = routeErr.Error()
	}
	encoded, err := json.Marshal(featureCollection{Type: "FeatureCollection", Features: []feature{{
		Type:       "Feature",
		Properties: properties,
		Geometry:   geometry{Type: "LineString", Line: coordinates},
	}}})
	if err != nil {
		return model.RouteUpdate{}, fmt.Errorf("encode route geometry: %w", err)
	}
	notice := "Station names were sent to transport.opendata.ch to look up their coordinates."
	if routeErr == nil {
		notice += " The coordinates were sent to the configured OSRM or Overpass service for road and track geometry."
	}
	return model.RouteUpdate{
		Status:     "estimated",
		Provider:   provider,
		Confidence: confidence,
		Summary: fmt.Sprintf("The loaded timetable has no trip between these stations on %s, the date tried for this journey, as for a line that runs only in another season; %s",
			tried.Format("2006-01-02"), path),
		GeoJSON:            encoded,
		ExternalDataNotice: notice,
		TimeEstimated:      true,
		DataVersion:        "station-coordinates",
	}, nil
}

// approximationMode guesses how a line without a timetable runs from its
// stations' icons: a bus stop at either end means a road, anything else that
// is not a boat is tried on the tracks first.
func approximationMode(stations []locatedStation) (string, string) {
	road, tram, water := false, false, false
	for _, station := range []locatedStation{stations[0], stations[len(stations)-1]} {
		switch station.icon {
		case "bus":
			road = true
		case "tram":
			tram = true
		case "ship":
			water = true
		}
	}
	switch {
	case water:
		return "ship", ""
	case road:
		return "BUS", "road"
	case tram:
		return "TRAM", "tram"
	default:
		return "train", "rail"
	}
}

// locateStation finds a station by its exact name. A fuzzy match would draw
// a confident line to the wrong place, so anything else is an error.
func (m *Matcher) locateStation(ctx context.Context, name string) (locatedStation, error) {
	endpoint, err := url.Parse(m.TransportURL)
	if err != nil {
		return locatedStation{}, fmt.Errorf("parse transport API URL: %w", err)
	}
	if !strings.HasSuffix(endpoint.Path, "/connections") {
		return locatedStation{}, fmt.Errorf("transport API URL %q does not end in /connections", m.TransportURL)
	}
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/connections") + "/locations"
	endpoint.RawQuery = url.Values{"query": {name}, "type": {"station"}}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return locatedStation{}, fmt.Errorf("create location request: %w", err)
	}
	request.Header.Set("User-Agent", m.UserAgent)
	response, err := m.Client.Do(request)
	if err != nil {
		return locatedStation{}, fmt.Errorf("query transport API locations: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return locatedStation{}, fmt.Errorf("transport API locations returned %s", response.Status)
	}
	var payload struct {
		Stations []struct {
			Name       string     `json:"name"`
			Icon       string     `json:"icon"`
			Coordinate coordinate `json:"coordinate"`
		} `json:"stations"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return locatedStation{}, fmt.Errorf("decode transport API locations: %w", err)
	}
	for _, candidate := range payload.Stations {
		if !strings.EqualFold(strings.Join(strings.Fields(candidate.Name), " "), strings.Join(strings.Fields(name), " ")) {
			continue
		}
		points := appendCoordinate(nil, candidate.Coordinate)
		if len(points) != 1 {
			continue
		}
		return locatedStation{name: candidate.Name, point: points[0], icon: candidate.Icon}, nil
	}
	return locatedStation{}, fmt.Errorf("%w %q", errStationNotFound, name)
}
