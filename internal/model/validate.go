package model

import (
	"fmt"
	"regexp"
	"strings"
)

// Ticket coverage values.
const (
	// CoverageRoute is a ticket from an origin to a destination.
	CoverageRoute = "route"
	// CoverageNetwork is a ticket valid across a network or area for a
	// period, such as a Tageskarte or a GA, with no route of its own.
	CoverageNetwork = "network"
	// CoverageSupplement is a ticket that carries no traveller of its own:
	// a bicycle ticket or a seat or bicycle-space reservation bought with
	// the traveller's ticket for the same day. It names stations, counts in
	// spend, and adds no trip, so the trip is not counted twice.
	CoverageSupplement = "supplement"
)

// HasOwnRoute tells whether a ticket of this coverage is a trip of its own
// that route matching should draw.
func HasOwnRoute(coverage string) bool {
	return coverage == CoverageRoute || coverage == ""
}

// RouteNotApplicable is the route status of a ticket without a fixed route.
// Nothing queues it, so it never reaches route matching.
const RouteNotApplicable = "not_applicable"

var (
	// A receipt prints a traveller's birth date as 21.04.1992; a station
	// name never contains a date in either notation.
	dottedDatePattern = regexp.MustCompile(`\b\d{1,2}\.\d{1,2}\.(\d{4}|\d{2})\b`)
	isoDatePattern    = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	// Seat and bicycle reservations print the carriage and the place on
	// their own lines.
	seatPattern   = regexp.MustCompile(`(?i)^(wagen|platz|voiture|place|carrozza|posto)\s+\d`)
	digitsPattern = regexp.MustCompile(`^[\d\s.:/'-]+$`)
)

// ValidateStationName rejects values that a receipt line can hold but a
// station name cannot: dates, a via list, a price, a seat, or bare numbers.
// It is the last guard against a parser mistake putting a traveller's birth
// date on the map and into route matching requests.
func ValidateStationName(name string) error {
	trimmed := strings.TrimSpace(name)
	lower := strings.ToLower(trimmed)
	switch {
	case trimmed == "":
		return fmt.Errorf("station name is empty")
	case dottedDatePattern.MatchString(trimmed), isoDatePattern.MatchString(trimmed):
		return fmt.Errorf("station name %q looks like a date", trimmed)
	case strings.HasPrefix(lower, "via "):
		return fmt.Errorf("station name %q is a via list", trimmed)
	case strings.HasPrefix(lower, "chf "):
		return fmt.Errorf("station name %q is a price", trimmed)
	case seatPattern.MatchString(trimmed):
		return fmt.Errorf("station name %q is a seat reservation", trimmed)
	case digitsPattern.MatchString(trimmed):
		return fmt.Errorf("station name %q is only numbers", trimmed)
	}
	return nil
}

// ValidateStations checks the station fields against the ticket's coverage:
// a route or a supplement needs a valid origin and destination, a network
// ticket has none.
func (j Journey) ValidateStations() error {
	switch j.Coverage {
	case CoverageNetwork:
		if j.OriginName != "" || j.DestinationName != "" || len(j.Via) > 0 {
			return fmt.Errorf("a ticket without a fixed route has no origin, destination or via stations")
		}
		return nil
	case CoverageRoute, CoverageSupplement, "":
	default:
		return fmt.Errorf("coverage must be %q, %q or %q", CoverageRoute, CoverageNetwork, CoverageSupplement)
	}
	if err := ValidateStationName(j.OriginName); err != nil {
		return fmt.Errorf("origin: %w", err)
	}
	if err := ValidateStationName(j.DestinationName); err != nil {
		return fmt.Errorf("destination: %w", err)
	}
	for _, via := range j.Via {
		if err := ValidateStationName(via); err != nil {
			return fmt.Errorf("via: %w", err)
		}
	}
	return nil
}
