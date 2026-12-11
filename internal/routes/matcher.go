package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"billett/internal/model"
)

const defaultTransportURL = "https://transport.opendata.ch/v1/connections"
const defaultGeOpsURL = "https://api.geops.io/routing/v1/"
const defaultOSRMURL = "https://router.project-osrm.org"
const defaultOverpassURL = "https://overpass.osm.ch/api/interpreter"

type Matcher struct {
	Client          *http.Client
	TransportURL    string
	GeOpsURL        string
	GeOpsAPIKey     string
	OSRMURL         string
	OverpassURL     string
	UserAgent       string
	NumberOfResults int
	Cache           GeometryCache
	// Now is the clock that decides which timetable is current; nil means
	// time.Now.
	Now func() time.Time
}

type GeometryCache interface {
	GetRouteGeometry(context.Context, string) (json.RawMessage, bool, error)
	PutRouteGeometry(context.Context, string, json.RawMessage, time.Duration) error
}

// ComparableRouteStore finds a stored route on the same corridor. It skips
// the journey being matched, whose own earlier route may be the wrong one
// being replaced.
type ComparableRouteStore interface {
	FindComparableRoute(ctx context.Context, excludeID, origin, destination string, via []string) (model.RouteUpdate, bool, error)
}

type ProgressFunc func(percent int, message string)

func NewMatcher(geOpsAPIKey string) *Matcher {
	return &Matcher{
		Client:          &http.Client{Timeout: 20 * time.Second},
		TransportURL:    defaultTransportURL,
		GeOpsURL:        defaultGeOpsURL,
		GeOpsAPIKey:     geOpsAPIKey,
		OSRMURL:         defaultOSRMURL,
		OverpassURL:     defaultOverpassURL,
		UserAgent:       "billett/1.0 (+https://github.com/noaahh/billett)",
		NumberOfResults: 6,
	}
}

func (m *Matcher) Match(ctx context.Context, journey model.Journey) (model.RouteUpdate, error) {
	return m.MatchWithProgress(ctx, journey, nil)
}

func (m *Matcher) MatchWithProgress(ctx context.Context, journey model.Journey, progress ProgressFunc) (model.RouteUpdate, error) {
	if journey.Coverage == model.CoverageNetwork {
		return model.RouteUpdate{}, errNoFixedRoute
	}
	reportProgress(progress, 10, "Reading journey times")
	validFrom, err := time.Parse(time.RFC3339, journey.ValidFrom)
	if err != nil {
		return model.RouteUpdate{}, fmt.Errorf("parse journey validity start: %w", err)
	}
	validTo, err := time.Parse(time.RFC3339, journey.ValidTo)
	if err != nil {
		return model.RouteUpdate{}, fmt.Errorf("parse journey validity end: %w", err)
	}
	location, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		return model.RouteUpdate{}, fmt.Errorf("load Swiss time zone: %w", err)
	}
	validFrom = validFrom.In(location)
	validTo = validTo.In(location)

	matchTime := validFrom
	timeEstimated := journey.TimeSource == "validity_window" || journey.TimeSource == "timetable_estimate"
	if timeEstimated {
		matchTime = estimatedDeparture(validFrom, validTo)
	}
	now := time.Now()
	if m.Now != nil {
		now = m.Now()
	}
	selected, confidence, ambiguous, err := m.findConnection(ctx, journey, matchTime, validFrom, validTo, progress)
	historicalApproximation := false
	unpublishedTimetable := false
	dataVersion := "transport.opendata.ch:" + matchTime.Format("2006-01-02")
	if err != nil && needsTimetableFallback(err, matchTime, now) {
		if comparableStore, ok := m.Cache.(ComparableRouteStore); ok {
			if comparable, found, comparableErr := comparableStore.FindComparableRoute(ctx, journey.ID, journey.OriginName, journey.DestinationName, journey.Via); comparableErr == nil && found {
				comparable.Status = "estimated"
				comparable.Provider = "local corridor history"
				comparable.Confidence = math.Min(0.65, comparable.Confidence)
				comparable.Summary = "Approximate route reused from another stored journey on the same corridor"
				comparable.ExternalDataNotice = "No external request was needed. Geometry was reused from the local journey history."
				comparable.TimeEstimated = true
				return comparable, nil
			}
		}
		// When the router names its loaded window, look the journey up on the
		// usable date nearest its time of year. The router has only some
		// winter weeks loaded in winter, so a summer-only line has no trip on
		// any of them; trying several would only find a detour, as on
		// 2026-12-11, when it answered a summer cogwheel ride with a
		// three-hour winter detour by bus and cable car. Without a trip,
		// approximateWithoutTimetable says so below.
		fallbackTime, seasonal := seasonalReference(matchTime, now, err)
		if !seasonal {
			fallbackTime = fallbackReference(matchTime, now, err)
		}
		fallback, fallbackConfidence, fallbackAmbiguous, fallbackErr := m.findConnection(ctx, journey, fallbackTime, fallbackTime, fallbackTime.Add(8*time.Hour), progress)
		if noService(fallbackErr) {
			// The loaded timetable has no trip between the two stations.
			// Rather than fail with no explanation, draw the route from the
			// stations' own coordinates and say what it is.
			approximation, approximationErr := m.approximateWithoutTimetable(ctx, journey, fallbackTime, progress)
			if approximationErr == nil {
				return approximation, nil
			}
			return model.RouteUpdate{}, fmt.Errorf("%w; %w (tried %s): %v", err, errNoServiceInLoadedTimetable, fallbackTime.Format("2006-01-02"), approximationErr)
		}
		if fallbackErr != nil {
			// Keep the original error first: it is the reason the journey's own
			// date could not be matched, and the dashboard explains it.
			err = fmt.Errorf("%w; current timetable fallback also failed: %v", err, fallbackErr)
		} else {
			unpublishedTimetable = !matchTime.Before(now.AddDate(0, -3, 0))
			selected, confidence, ambiguous, err = fallback, fallbackConfidence, fallbackAmbiguous, nil
			matchTime = fallbackTime
			historicalApproximation = true
			timeEstimated = true
			dataVersion = "current-timetable:" + fallbackTime.Format("2006-01-02")
		}
	}
	if err != nil {
		return model.RouteUpdate{}, err
	}

	geoJSON, summary := connectionGeoJSON(selected)
	provider := "transport.opendata.ch stop sequence"
	cacheHits := 0
	if m.GeOpsAPIKey != "" {
		reportProgress(progress, 40, "Tracing scheduled sections with geOps")
		if geOpsGeoJSON, geOpsErr := m.fetchGeOpsGeometry(ctx, selected); geOpsErr == nil && len(geOpsGeoJSON.Features) > 0 {
			geoJSON = geOpsGeoJSON
			provider = "transport.opendata.ch + geOps routing"
		}
	} else {
		reportProgress(progress, 40, "Tracing scheduled sections on the transport network")
		networkGeoJSON, refinedSections, hits, networkErr := m.fetchOpenNetworkGeometry(ctx, selected, func(completed, total, sectionCacheHits int) {
			cacheHits = sectionCacheHits
			percent := 40
			if total > 0 {
				percent += int(math.Round(float64(completed) / float64(total) * 50))
			}
			message := fmt.Sprintf("Traced section %d of %d", completed, total)
			if sectionCacheHits > 0 {
				message += fmt.Sprintf(" using %d cached segment(s)", sectionCacheHits)
			}
			reportProgress(progress, percent, message)
		})
		cacheHits = hits
		if len(networkGeoJSON.Features) > 0 {
			geoJSON = networkGeoJSON
		}
		if networkErr == nil && refinedSections > 0 {
			provider = "transport.opendata.ch + OpenStreetMap routing"
		}
	}

	status := "matched"
	if ambiguous {
		status = "ambiguous"
	}
	if historicalApproximation {
		status = "estimated"
		summary = "Approximate historical route using current timetable topology"
		if unpublishedTimetable {
			summary = "Timetable for this date is not published; route uses current timetable topology"
		}
		provider = "current timetable topology approximation + " + provider
	}
	encoded, err := json.Marshal(geoJSON)
	if err != nil {
		return model.RouteUpdate{}, fmt.Errorf("encode route geometry: %w", err)
	}
	notice := "Matched using origin, destination, journey date, and validity time sent to transport.opendata.ch."
	if timeEstimated {
		notice += " The ticket did not contain an observed departure time, so the selected connection is a timetable estimate."
	}
	if historicalApproximation {
		notice += " The original timetable was unavailable, so route topology came from the current timetable and may differ historically."
	}
	if m.GeOpsAPIKey != "" {
		notice += " Stop coordinates were sent to api.geops.io for network geometry."
	} else if provider == "transport.opendata.ch + OpenStreetMap routing" {
		notice += " Scheduled stop coordinates were sent to the configured OSRM or Overpass service for road and track geometry."
	}
	reportProgress(progress, 95, "Saving matched route")
	return model.RouteUpdate{
		Status:             status,
		Provider:           provider,
		Confidence:         confidence,
		Summary:            summary,
		GeoJSON:            encoded,
		ExternalDataNotice: notice,
		CacheHits:          cacheHits,
		TimeEstimated:      timeEstimated,
		DataVersion:        dataVersion,
	}, nil
}

// estimatedDeparture picks the lookup time for a journey whose receipt holds
// no departure time. Noon suits a ticket valid all day, but a ticket valid for
// two hours in the evening was not used at noon, so the time stays inside the
// validity window.
func estimatedDeparture(validFrom, validTo time.Time) time.Time {
	noon := time.Date(validFrom.Year(), validFrom.Month(), validFrom.Day(), 12, 0, 0, 0, validFrom.Location())
	if noon.Before(validFrom) || noon.After(validTo) {
		return validFrom
	}
	return noon
}

// needsTimetableFallback tells whether a failed lookup should fall back to
// local corridor history or the current timetable. The upstream router loads
// only the current timetable period, which moves at every December timetable
// change, so a date outside it fails whatever the journey's age; older
// journeys fall back on any error, as before.
func needsTimetableFallback(err error, matchTime, now time.Time) bool {
	var windowErr *TimetableWindowError
	if errors.As(err, &windowErr) || errors.Is(err, errNoConnectionInWindow) || errors.Is(err, errNoCandidates) {
		return true
	}
	return matchTime.Before(now.AddDate(0, -3, 0))
}

// fallbackReference picks a date in the loaded timetable on the original
// weekday and at the original time of day.
func fallbackReference(original, now time.Time, cause error) time.Time {
	reference := currentTimetableReference(original, now)
	var windowErr *TimetableWindowError
	if !errors.As(cause, &windowErr) || windowErr.WindowStart.IsZero() {
		return reference
	}
	// On 2026-12-11 the router answered queries for 2026-12-03, the first day
	// of its window, with connections of the next day, so stay a day inside.
	first := windowErr.WindowStart.AddDate(0, 0, 1)
	last := windowErr.WindowEnd.AddDate(0, 0, -1)
	if reference.Before(first) || !reference.Before(last) {
		reference = sameWeekdayOnOrAfter(original, first)
	}
	return reference
}

func currentTimetableReference(original, now time.Time) time.Time {
	return sameWeekdayOnOrAfter(original, now.AddDate(0, 0, 7))
}

func sameWeekdayOnOrAfter(original, earliest time.Time) time.Time {
	reference := earliest.In(original.Location())
	daysUntilWeekday := (int(original.Weekday()) - int(reference.Weekday()) + 7) % 7
	reference = reference.AddDate(0, 0, daysUntilWeekday)
	return time.Date(reference.Year(), reference.Month(), reference.Day(), original.Hour(), original.Minute(), 0, 0, original.Location())
}

func reportProgress(progress ProgressFunc, percent int, message string) {
	if progress != nil {
		progress(percent, message)
	}
}

var (
	errNoFixedRoute               = errors.New("ticket has no fixed route")
	errNoServiceInLoadedTimetable = errors.New("no trip between these stations in the loaded timetable, as for a line that runs only in another season")
	errNoCandidates               = errors.New("transport API returned no route candidates")
	errNoConnectionInWindow       = errors.New("transport API returned no connection within the journey's time window")
	errStationNotFound            = errors.New("transport API found no station named")
)

// TimetableWindowError is the router's refusal of a date outside the
// timetable period it has loaded. The window is zero when the message did not
// have the expected shape.
type TimetableWindowError struct {
	Status      string
	Body        string
	QueryTime   time.Time
	WindowStart time.Time
	WindowEnd   time.Time
}

func (e *TimetableWindowError) Error() string {
	return fmt.Sprintf("transport API returned %s: %s", e.Status, e.Body)
}

const timetableWindowMarker = "outside of loaded timetable window"

// The router reports times in UTC: a query for 12:00 in Zurich in December
// comes back as 11:00.
var timetableWindowPattern = regexp.MustCompile(`query time (\d{4}-\d{2}-\d{2} \d{2}:\d{2}) is outside of loaded timetable window \[(\d{4}-\d{2}-\d{2} \d{2}:\d{2}), (\d{4}-\d{2}-\d{2} \d{2}:\d{2})\[`)

func parseTimetableWindowError(status, body string) *TimetableWindowError {
	result := &TimetableWindowError{Status: status, Body: body}
	matches := timetableWindowPattern.FindStringSubmatch(body)
	if len(matches) != 4 {
		return result
	}
	var parsed [3]time.Time
	for index, value := range matches[1:] {
		instant, err := time.ParseInLocation("2006-01-02 15:04", value, time.UTC)
		if err != nil {
			return result
		}
		parsed[index] = instant
	}
	if !parsed[2].After(parsed[1]) {
		return result
	}
	result.QueryTime, result.WindowStart, result.WindowEnd = parsed[0], parsed[1], parsed[2]
	return result
}

// findConnection looks up connections from reference and selects the one
// that fits the journey's time window.
func (m *Matcher) findConnection(
	ctx context.Context,
	journey model.Journey,
	reference, windowStart, windowEnd time.Time,
	progress ProgressFunc,
) (connection, float64, bool, error) {
	reportProgress(progress, 15, "Finding timetable connections")
	connections, err := m.fetchConnections(ctx, journey, reference)
	if len(journey.Via) > 0 && errors.Is(err, errNoCandidates) {
		// The via stations are a hint from the ticket. A name the router
		// does not know empties the whole answer, so ask without them.
		direct := journey
		direct.Via = nil
		connections, err = m.fetchConnections(ctx, direct, reference)
	}
	if err != nil {
		return connection{}, 0, false, err
	}
	reportProgress(progress, 30, "Selecting the closest connection")
	return selectConnection(connections, reference, windowStart, windowEnd)
}

func (m *Matcher) fetchConnections(ctx context.Context, journey model.Journey, validFrom time.Time) ([]connection, error) {
	endpoint, err := url.Parse(m.TransportURL)
	if err != nil {
		return nil, fmt.Errorf("parse transport API URL: %w", err)
	}
	query := endpoint.Query()
	query.Set("from", journey.OriginName)
	query.Set("to", journey.DestinationName)
	for _, via := range viaStations(journey.Via) {
		query.Add("via[]", via)
	}
	query.Set("date", validFrom.Format("2006-01-02"))
	query.Set("time", validFrom.Format("15:04"))
	limit := m.NumberOfResults
	if limit <= 0 {
		limit = 6
	}
	query.Set("limit", strconv.Itoa(limit))
	endpoint.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create transport API request: %w", err)
	}
	request.Header.Set("User-Agent", m.UserAgent)
	response, err := m.Client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("query transport API: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
		detail := strings.TrimSpace(string(body))
		if strings.Contains(detail, timetableWindowMarker) {
			return nil, parseTimetableWindowError(response.Status, detail)
		}
		return nil, fmt.Errorf("transport API returned %s: %s", response.Status, detail)
	}
	var payload struct {
		Connections []connection `json:"connections"`
		From        *station     `json:"from"`
		To          *station     `json:"to"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode transport API response: %w", err)
	}
	if len(payload.Connections) == 0 {
		// An unknown station comes back as an empty answer with a null
		// station, which no other date would fix.
		if payload.From == nil && payload.To != nil {
			return nil, fmt.Errorf("%w %q", errStationNotFound, journey.OriginName)
		}
		if payload.To == nil && payload.From != nil {
			return nil, fmt.Errorf("%w %q", errStationNotFound, journey.DestinationName)
		}
		return nil, errNoCandidates
	}
	return payload.Connections, nil
}

// candidateSlack is how far outside the journey's time window a departure
// may lie. Scores reach zero at the same distance from the reference.
const candidateSlack = 90 * time.Minute

// selectConnection scores candidates by their distance from reference and
// drops those departing well outside the window. The router answers a date
// without trips, such as the first day of a new timetable, with connections
// of the next morning instead of an error; picking one of them put a 04:59
// train on a ticket valid from 20:37 to 22:37.
func selectConnection(connections []connection, reference, windowStart, windowEnd time.Time) (connection, float64, bool, error) {
	type scored struct {
		connection connection
		score      float64
	}
	earliest := windowStart.Add(-candidateSlack)
	latest := windowEnd.Add(candidateSlack)
	items := make([]scored, 0, len(connections))
	usable := 0
	for _, candidate := range connections {
		departure, depErr := parseAPITime(candidate.From.Departure)
		arrival, arrErr := parseAPITime(candidate.To.Arrival)
		if depErr != nil || arrErr != nil {
			continue
		}
		usable++
		if departure.Before(earliest) || departure.After(latest) {
			continue
		}
		delta := math.Abs(departure.Sub(reference).Minutes())
		score := math.Max(0, 1-delta/candidateSlack.Minutes())
		if !departure.Before(reference.Add(-5*time.Minute)) && !arrival.After(windowEnd.Add(15*time.Minute)) {
			score = math.Min(1, score+0.05)
		}
		items = append(items, scored{connection: candidate, score: score})
	}
	if usable == 0 {
		return connection{}, 0, false, fmt.Errorf("transport API candidates had no usable timestamps")
	}
	if len(items) == 0 {
		return connection{}, 0, false, fmt.Errorf("%w (%s to %s)", errNoConnectionInWindow,
			windowStart.Format("2006-01-02 15:04"), windowEnd.Format("2006-01-02 15:04"))
	}
	sort.SliceStable(items, func(left, right int) bool { return items[left].score > items[right].score })
	ambiguous := items[0].score < 0.75
	if len(items) > 1 && items[0].score-items[1].score < 0.1 {
		ambiguous = true
	}
	return items[0].connection, math.Round(items[0].score*100) / 100, ambiguous, nil
}

func connectionGeoJSON(selected connection) (featureCollection, string) {
	collection := featureCollection{Type: "FeatureCollection", Features: make([]feature, 0)}
	labels := make([]string, 0)
	for index, section := range selected.Sections {
		coordinates := sectionCoordinates(section)
		if len(coordinates) < 2 {
			continue
		}
		mode, line := sectionModeAndLine(section)
		label := strings.TrimSpace(strings.Join([]string{mode, line}, " "))
		if label != "" && (len(labels) == 0 || labels[len(labels)-1] != label) {
			labels = append(labels, label)
		}
		collection.Features = append(collection.Features, feature{
			Type: "Feature",
			Properties: map[string]any{
				"section": index,
				"mode":    mode,
				"line":    line,
				"source":  "scheduled stop sequence",
			},
			Geometry: geometry{Type: "LineString", Line: coordinates},
		})
	}
	departure := clockValue(selected.From.Departure)
	arrival := clockValue(selected.To.Arrival)
	summary := strings.Join(labels, " · ")
	if departure != "" && arrival != "" {
		if summary != "" {
			summary += " · "
		}
		summary += departure + "–" + arrival
	}
	return collection, summary
}

func (m *Matcher) fetchGeOpsGeometry(ctx context.Context, selected connection) (featureCollection, error) {
	result := featureCollection{Type: "FeatureCollection", Features: make([]feature, 0)}
	for index, section := range selected.Sections {
		coordinates := sectionCoordinates(section)
		if len(coordinates) < 2 {
			continue
		}
		mode, line := sectionModeAndLine(section)
		geOpsMode := geOpsMode(mode)
		if geOpsMode == "" {
			continue
		}
		viaParts := make([]string, 0, len(coordinates))
		for _, coordinate := range coordinates {
			viaParts = append(viaParts, fmt.Sprintf("%.6f,%.6f", coordinate[0], coordinate[1]))
		}
		endpoint, err := url.Parse(m.GeOpsURL)
		if err != nil {
			return featureCollection{}, err
		}
		query := endpoint.Query()
		query.Set("via", strings.Join(viaParts, "|"))
		query.Set("mot", geOpsMode)
		query.Set("resolve-hops", "true")
		query.Set("length", "true")
		query.Set("key", m.GeOpsAPIKey)
		endpoint.RawQuery = query.Encode()

		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return featureCollection{}, err
		}
		request.Header.Set("User-Agent", m.UserAgent)
		response, err := m.Client.Do(request)
		if err != nil {
			return featureCollection{}, err
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			return featureCollection{}, fmt.Errorf("geOps routing returned %s", response.Status)
		}
		var raw struct {
			Type     string          `json:"type"`
			Features json.RawMessage `json:"features"`
		}
		if err := json.NewDecoder(response.Body).Decode(&raw); err != nil {
			response.Body.Close()
			return featureCollection{}, err
		}
		response.Body.Close()
		var features []feature
		if err := json.Unmarshal(raw.Features, &features); err != nil {
			return featureCollection{}, err
		}
		for featureIndex := range features {
			if features[featureIndex].Properties == nil {
				features[featureIndex].Properties = map[string]any{}
			}
			features[featureIndex].Properties["section"] = index
			features[featureIndex].Properties["mode"] = mode
			features[featureIndex].Properties["line"] = line
			features[featureIndex].Properties["source"] = "geOps routing"
		}
		result.Features = append(result.Features, features...)
	}
	if len(result.Features) == 0 {
		return featureCollection{}, fmt.Errorf("geOps returned no usable route geometry")
	}
	return result, nil
}

func sectionCoordinates(section section) [][]float64 {
	coordinates := make([][]float64, 0)
	coordinates = appendCoordinate(coordinates, section.Departure.Station.Coordinate)
	if section.Journey != nil {
		for _, stop := range section.Journey.PassList {
			coordinates = appendCoordinate(coordinates, stop.Station.Coordinate)
		}
	}
	coordinates = appendCoordinate(coordinates, section.Arrival.Station.Coordinate)
	return coordinates
}

func appendCoordinate(coordinates [][]float64, value coordinate) [][]float64 {
	latitude, latOK := value.X.Value()
	longitude, lonOK := value.Y.Value()
	if !latOK || !lonOK || latitude == 0 || longitude == 0 {
		return coordinates
	}
	next := []float64{longitude, latitude}
	if len(coordinates) > 0 {
		last := coordinates[len(coordinates)-1]
		if last[0] == next[0] && last[1] == next[1] {
			return coordinates
		}
	}
	return append(coordinates, next)
}

func sectionModeAndLine(section section) (string, string) {
	if section.Journey == nil {
		return "walk", ""
	}
	mode := strings.TrimSpace(section.Journey.Category)
	line := strings.TrimSpace(section.Journey.Number)
	if line == "" {
		line = strings.TrimSpace(section.Journey.Name)
	}
	return mode, line
}

func geOpsMode(mode string) string {
	upper := strings.ToUpper(mode)
	switch {
	case networkMode(mode) == "road":
		return "bus"
	case networkMode(mode) == "tram":
		return "tram"
	case strings.Contains(upper, "SHIP") || strings.Contains(upper, "BAT"):
		return "ferry"
	case strings.Contains(upper, "GONDOLA") || strings.Contains(upper, "CABLE"):
		return "gondola"
	case upper == "":
		return ""
	default:
		return "rail"
	}
}

func clockValue(value string) string {
	parsed, err := parseAPITime(value)
	if err != nil {
		return ""
	}
	return parsed.Format("15:04")
}

func parseAPITime(value string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05-0700"} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported API timestamp %q", value)
}

type floatValue float64

func (f *floatValue) UnmarshalJSON(data []byte) error {
	value := strings.Trim(string(data), `"`)
	if value == "" || value == "null" {
		*f = 0
		return nil
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return err
	}
	*f = floatValue(parsed)
	return nil
}

func (f floatValue) Value() (float64, bool) {
	value := float64(f)
	return value, !math.IsNaN(value) && !math.IsInf(value, 0)
}

type coordinate struct {
	X floatValue `json:"x"`
	Y floatValue `json:"y"`
}

type station struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Coordinate coordinate `json:"coordinate"`
}

type stop struct {
	Station   station `json:"station"`
	Arrival   string  `json:"arrival"`
	Departure string  `json:"departure"`
}

type journeyDetail struct {
	Name     string `json:"name"`
	Category string `json:"category"`
	Number   string `json:"number"`
	Operator string `json:"operator"`
	To       string `json:"to"`
	PassList []stop `json:"passList"`
}

type section struct {
	Journey   *journeyDetail `json:"journey"`
	Departure stop           `json:"departure"`
	Arrival   stop           `json:"arrival"`
}

type connection struct {
	From     stop      `json:"from"`
	To       stop      `json:"to"`
	Duration string    `json:"duration"`
	Products []string  `json:"products"`
	Sections []section `json:"sections"`
}

type featureCollection struct {
	Type     string    `json:"type"`
	Features []feature `json:"features"`
}

type feature struct {
	Type       string         `json:"type"`
	Properties map[string]any `json:"properties,omitempty"`
	Geometry   geometry       `json:"geometry"`
}

type geometry struct {
	Type        string          `json:"type"`
	Coordinates json.RawMessage `json:"-"`
	Line        [][]float64     `json:"-"`
}

func (g geometry) MarshalJSON() ([]byte, error) {
	if len(g.Coordinates) > 0 {
		return json.Marshal(struct {
			Type        string          `json:"type"`
			Coordinates json.RawMessage `json:"coordinates"`
		}{Type: g.Type, Coordinates: g.Coordinates})
	}
	return json.Marshal(struct {
		Type        string      `json:"type"`
		Coordinates [][]float64 `json:"coordinates"`
	}{Type: g.Type, Coordinates: g.Line})
}

func (g *geometry) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	g.Type = raw.Type
	g.Coordinates = raw.Coordinates
	return nil
}
