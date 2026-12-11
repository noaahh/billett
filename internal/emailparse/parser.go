package emailparse

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"billett/internal/model"
)

var validityPattern = regexp.MustCompile(`(?i)^g.ltig:\s*(\d{2}\.\d{2}\.\d{4}\s+\d{2}:\d{2})\s*[–-]\s*(\d{2}\.\d{2}\.\d{4}\s+\d{2}:\d{2})$`)
var onlineTicketSectionPattern = regexp.MustCompile(`^\+\+ Abschnitt \d+: Billett \d+$`)

const routeExternalNotice = "Route matching sends origin, destination, journey date, and validity time to transport.opendata.ch. " +
	"If GEOPS_API_KEY is configured, matched stop coordinates are also sent to api.geops.io."

const ParserVersion = "4"

// ErrNoTicket is the parse error for an order that holds no ticket to travel
// on, such as a Halbtax subscription, which the online-purchase email lists
// without a ticket section. Such an email is rejected rather than failed:
// there is nothing for a later parser to recover from it.
var ErrNoTicket = errors.New("the order holds no ticket to travel on, such as a subscription")

func IsSupportedSubject(subject string) bool {
	key := strings.ToLower(subject)
	return strings.Contains(key, "easyride kaufquittung") ||
		strings.Contains(key, "ihr online-kauf bei der sbb")
}

func Parse(raw []byte, sourceFilename string) (model.Journey, error) {
	journeys, err := ParseAll(raw, sourceFilename)
	if err != nil {
		return model.Journey{}, err
	}
	if len(journeys) != 1 {
		return model.Journey{}, fmt.Errorf("email contains %d journeys", len(journeys))
	}
	return journeys[0], nil
}

func ParseAll(raw []byte, sourceFilename string) ([]model.Journey, error) {
	header, bodyReader, err := readMessage(raw)
	if err != nil {
		return nil, fmt.Errorf("read email: %w", err)
	}

	subject, err := new(mime.WordDecoder).DecodeHeader(header.Get("Subject"))
	if err != nil {
		subject = header.Get("Subject")
	}

	plainParts, htmlParts, err := extractBodies(header, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("extract email body: %w", err)
	}
	body := strings.Join(plainParts, "\n")
	if strings.TrimSpace(body) == "" && len(htmlParts) > 0 {
		body = stripHTML(strings.Join(htmlParts, "\n"))
	}
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("email has no readable body")
	}

	var journeys []model.Journey
	subjectKey := strings.ToLower(subject)
	switch {
	case strings.Contains(subjectKey, "easyride kaufquittung"):
		journeys, err = parseEasyRideText(body)
		if err != nil {
			return nil, err
		}
	case strings.Contains(subjectKey, "ihr online-kauf bei der sbb"):
		journeys, err = parseOnlinePurchaseText(body)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported email subject %q", subject)
	}

	messageID := strings.TrimSpace(header.Get("Message-ID"))
	for index := range journeys {
		hash := sha256.New()
		_, _ = hash.Write(raw)
		if len(journeys) > 1 {
			_, _ = fmt.Fprintf(hash, "\x00billett-ticket-%d", index+1)
			if messageID != "" {
				journeys[index].MessageID = fmt.Sprintf("%s#ticket-%d", messageID, index+1)
			}
		} else {
			journeys[index].MessageID = messageID
		}
		journeys[index].SourceHash = hex.EncodeToString(hash.Sum(nil))
		journeys[index].SourceFilename = sourceFilename
		journeys[index].EmailSubject = subject
		journeys[index].Sender = strings.TrimSpace(header.Get("From"))
		if journeys[index].RouteStatus == "" {
			journeys[index].RouteStatus = "pending"
		}
		journeys[index].Currency = "CHF"
	}
	return journeys, nil
}

// easyRideRide is one ride of an EasyRide receipt: "Reise von", "nach" and
// "Klasse" lines.
type easyRideRide struct {
	origin, destination, class string
}

// easyRideArticle is one ticket EasyRide billed for the rides. Its validity
// starts when the ride that needed it started; a route ticket is valid all
// day.
type easyRideArticle struct {
	name, detail, tariff string
	validFrom, validTo   string
}

// parseEasyRideText reads an EasyRide receipt. A day with one ride says
// "Ihre Fahrt vom"; a day with several says "Ihre Fahrten vom", lists every
// ride, then the tickets EasyRide billed for all of them together:
//
//	Ihre Fahrten vom 14.03.2026
//	Reise von Station A
//	nach Station B
//	Klasse 2. Klasse
//	Reise von Station B
//	nach Station C
//	Klasse 2. Klasse
//	Verrechnete Billette
//	Artikel
//	Zone Einzelbillett            (one or more articles, in no ride order)
//	...
//
// The articles do not map to rides: EasyRide picks the cheapest tickets for
// the whole day, so one zone ticket can cover two rides and one ride can need
// two tickets.
func parseEasyRideText(body string) ([]model.Journey, error) {
	lines := normalizedLines(body)
	journeyLine := findLine(lines, func(line string) bool {
		return strings.HasPrefix(line, "Ihre Fahrt vom ") || strings.HasPrefix(line, "Ihre Fahrten vom ")
	})
	if journeyLine < 0 {
		return nil, fmt.Errorf("EasyRide journey block not found")
	}
	_, journeyDateRaw, _ := strings.Cut(lines[journeyLine], " vom ")
	journeyDate, err := parseDate(strings.TrimSpace(journeyDateRaw))
	if err != nil {
		return nil, fmt.Errorf("parse journey date: %w", err)
	}

	var rides []easyRideRide
	index := journeyLine + 1
	for index < len(lines) && strings.HasPrefix(lines[index], "Reise von ") {
		if index+1 >= len(lines) || !strings.HasPrefix(lines[index+1], "nach ") {
			return nil, fmt.Errorf("EasyRide origin or destination not found")
		}
		ride := easyRideRide{
			origin:      strings.TrimSpace(strings.TrimPrefix(lines[index], "Reise von ")),
			destination: strings.TrimSpace(strings.TrimPrefix(lines[index+1], "nach ")),
		}
		index += 2
		if index < len(lines) && strings.HasPrefix(lines[index], "Klasse ") {
			ride.class = strings.TrimSpace(strings.TrimPrefix(lines[index], "Klasse "))
			index++
		}
		rides = append(rides, ride)
	}
	if len(rides) == 0 {
		return nil, fmt.Errorf("EasyRide origin or destination not found")
	}

	articles, err := easyRideArticles(lines[index:])
	if err != nil {
		return nil, err
	}
	if len(articles) == 0 {
		return nil, fmt.Errorf("EasyRide validity interval not found")
	}
	amount, err := parseCHF(valueAfter(lines, "Betrag"))
	if err != nil {
		return nil, err
	}
	reference := ""
	for _, line := range lines {
		if strings.HasPrefix(line, "Referenznummer ") {
			reference = strings.TrimSpace(strings.TrimPrefix(line, "Referenznummer "))
			break
		}
	}

	base := model.Journey{
		OrderNumber:         inlineValue(lines, "Bestellnummer"),
		ReferenceNumber:     reference,
		JourneyDate:         journeyDate,
		Coverage:            model.CoverageRoute,
		FareReduction:       articles[0].tariff,
		PaymentMethod:       valueAfter(lines, "Zahlungsmittel"),
		EvidenceType:        "observed",
		OccurrenceStatus:    "confirmed",
		RouteStatus:         "pending",
		RouteExternalNotice: routeExternalNotice,
	}
	journeys := make([]model.Journey, 0, len(rides))
	if len(rides) == 1 {
		// The first ticket's validity starts when the ride did.
		journey := base
		journey.OriginName, journey.DestinationName = rides[0].origin, rides[0].destination
		journey.TravelClass = rides[0].class
		journey.ValidFrom, journey.ValidTo = articles[0].validFrom, articles[0].validTo
		journey.FareProduct, journey.FareDetail = articles[0].name, articles[0].detail
		journey.PriceCents = amount
		journey.TimeSource = "recorded"
		journeys = append(journeys, journey)
	} else {
		// Which ticket started with which ride is not on the receipt, so
		// every ride gets the span of all the tickets and asks for its
		// times. The amount was charged once for the day and stays whole
		// on the first ride, rather than split into fares SBB never set.
		validFrom, validTo := articles[0].validFrom, articles[0].validTo
		names := make([]string, 0, len(articles))
		for _, article := range articles {
			if instant(article.validFrom).Before(instant(validFrom)) {
				validFrom = article.validFrom
			}
			if instant(article.validTo).After(instant(validTo)) {
				validTo = article.validTo
			}
			if !slices.Contains(names, article.name) {
				names = append(names, article.name)
			}
		}
		for number, ride := range rides {
			journey := base
			journey.OriginName, journey.DestinationName = ride.origin, ride.destination
			journey.TravelClass = ride.class
			journey.ValidFrom, journey.ValidTo = validFrom, validTo
			journey.FareProduct = strings.Join(names, " + ")
			journey.TimeSource = "validity_window"
			journey.RouteTimeEstimated = true
			if number == 0 {
				journey.PriceCents = amount
				journey.FareDetail = fmt.Sprintf("ride 1 of %d, charged for all of them", len(rides))
			} else {
				journey.FareDetail = fmt.Sprintf("ride %d of %d, charged with ride 1", number+1, len(rides))
			}
			journeys = append(journeys, journey)
		}
	}
	for _, journey := range journeys {
		if err := journey.ValidateStations(); err != nil {
			return nil, fmt.Errorf("unexpected EasyRide layout: %w", err)
		}
	}
	return journeys, nil
}

// instant reads a timestamp parseLocalDateTime wrote; the offset differs
// across a change to or from summer time, so the strings do not sort.
func instant(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339, value)
	return parsed
}

// easyRideArticles reads the billed tickets after the rides. Each starts at
// an "Artikel" line with its name and, unless the reference follows at
// once, a detail such as the zones.
func easyRideArticles(lines []string) ([]easyRideArticle, error) {
	var articles []easyRideArticle
	for index := 0; index < len(lines); index++ {
		if lines[index] == "Total" {
			break
		}
		if lines[index] != "Artikel" || index+1 >= len(lines) {
			continue
		}
		article := easyRideArticle{name: lines[index+1]}
		if index+2 < len(lines) && !strings.HasPrefix(lines[index+2], "Referenznummer") {
			article.detail = lines[index+2]
		}
		for next := index + 1; next < len(lines) && lines[next] != "Artikel" && lines[next] != "Total"; next++ {
			if lines[next] == "Tarif" && next+1 < len(lines) && article.tariff == "" {
				article.tariff = lines[next+1]
			}
			matches := validityPattern.FindStringSubmatch(lines[next])
			if len(matches) != 3 || article.validFrom != "" {
				continue
			}
			var err error
			if article.validFrom, err = parseLocalDateTime(matches[1]); err != nil {
				return nil, fmt.Errorf("parse validity start: %w", err)
			}
			if article.validTo, err = parseLocalDateTime(matches[2]); err != nil {
				return nil, fmt.Errorf("parse validity end: %w", err)
			}
		}
		if article.validFrom == "" {
			return nil, fmt.Errorf("EasyRide validity interval not found")
		}
		articles = append(articles, article)
	}
	return articles, nil
}

func parseOnlinePurchaseText(body string) ([]model.Journey, error) {
	lines := normalizedLines(body)
	var sectionStarts []int
	for index, line := range lines {
		if onlineTicketSectionPattern.MatchString(line) {
			sectionStarts = append(sectionStarts, index)
		}
	}
	if len(sectionStarts) == 0 {
		if findLine(lines, func(line string) bool { return strings.HasPrefix(line, "Bestell-Nr.:") }) >= 0 {
			return nil, ErrNoTicket
		}
		return nil, fmt.Errorf("online purchase ticket block not found")
	}

	journeys := make([]model.Journey, 0, len(sectionStarts))
	roles := make([]ticketRole, 0, len(sectionStarts))
	for ticketIndex, start := range sectionStarts {
		end := len(lines)
		if ticketIndex+1 < len(sectionStarts) {
			end = sectionStarts[ticketIndex+1]
		}
		for index := start + 1; index < end; index++ {
			if strings.HasPrefix(lines[index], "[Ende Abschnitt ") {
				end = index
				break
			}
		}
		journey, role, err := parseOnlineTicketBlock(lines[start+1 : end])
		if err != nil {
			return nil, fmt.Errorf("parse online ticket %d: %w", ticketIndex+1, err)
		}
		journeys = append(journeys, journey)
		roles = append(roles, role)
	}
	markSupplements(journeys, roles)
	return journeys, nil
}

// markSupplements keeps one trip per journey an order pays for. A bicycle
// ticket or a reservation carries nobody: bought with a traveller's ticket
// for the same day, it goes with that ticket and becomes a supplement, which
// counts in spend but not as a trip. Without a traveller's ticket that day,
// as when the traveller rides on a pass, the first bicycle ticket (or else
// the first reservation) for each origin and destination stands for the
// trip, and the others for it, such as a second bicycle, are supplements.
func markSupplements(journeys []model.Journey, roles []ticketRole) {
	travellerDays := make(map[string]bool)
	for index, journey := range journeys {
		if roles[index] == roleTraveller {
			travellerDays[journey.JourneyDate] = true
		}
	}
	carriers := make(map[string]int)
	for _, role := range []ticketRole{roleBicycle, roleReservation} {
		for index, journey := range journeys {
			if roles[index] != role || journey.Coverage != model.CoverageRoute || travellerDays[journey.JourneyDate] {
				continue
			}
			key := journey.JourneyDate + "\x00" + strings.ToLower(journey.OriginName) + "\x00" + strings.ToLower(journey.DestinationName)
			if _, taken := carriers[key]; !taken {
				carriers[key] = index
			}
		}
	}
	for index := range journeys {
		// A bicycle day pass has no stations to keep and stays a pass.
		if roles[index] == roleTraveller || journeys[index].Coverage != model.CoverageRoute {
			continue
		}
		key := journeys[index].JourneyDate + "\x00" + strings.ToLower(journeys[index].OriginName) + "\x00" + strings.ToLower(journeys[index].DestinationName)
		if carrier, ok := carriers[key]; ok && carrier == index {
			continue
		}
		journeys[index].Coverage = model.CoverageSupplement
		journeys[index].RouteStatus = model.RouteNotApplicable
		journeys[index].RouteTimeEstimated = false
		journeys[index].RouteExternalNotice = ""
	}
}

// ticketRole tells whom a ticket carries.
type ticketRole int

const (
	// roleTraveller is a ticket for the traveller: a route ticket, a pass
	// or a class upgrade.
	roleTraveller ticketRole = iota
	// roleBicycle is a ticket for a bicycle, whose fare line says "Velo".
	roleBicycle
	// roleReservation is a seat or bicycle-space reservation, which is no
	// ticket to travel on.
	roleReservation
)

func parseOnlineTicketBlock(lines []string) (model.Journey, ticketRole, error) {
	priceIndex := findLine(lines, func(line string) bool { return strings.HasPrefix(line, "CHF ") })
	if priceIndex < 2 {
		return model.Journey{}, 0, fmt.Errorf("ticket product, route, or price not found")
	}
	amount, err := parseCHF(lines[priceIndex])
	if err != nil {
		return model.Journey{}, 0, err
	}

	validFrom, validTo, err := onlineTicketValidity(lines)
	if err != nil {
		return model.Journey{}, 0, err
	}

	layout, err := onlineTicketLayout(lines[:priceIndex-1])
	if err != nil {
		return model.Journey{}, 0, err
	}
	travelClass, fareDetail, fareReduction := splitFareLine(lines[priceIndex-1])
	if extra := append(slices.Clone(layout.details), layout.seats...); len(extra) > 0 {
		fareDetail = strings.Join(append(nonEmpty(fareDetail), extra...), ", ")
	}

	journey := model.Journey{
		OrderNumber:         valueForLabel(lines, "Bestell-Nr.:"),
		ReferenceNumber:     valueForLabel(lines, "Referenz-Nr.:"),
		JourneyDate:         validFrom[:10],
		OriginName:          layout.origin,
		DestinationName:     layout.destination,
		Via:                 layout.via,
		Coverage:            model.CoverageRoute,
		ValidFrom:           validFrom,
		ValidTo:             validTo,
		TravelClass:         travelClass,
		FareProduct:         layout.product,
		FareDetail:          fareDetail,
		FareReduction:       fareReduction,
		PriceCents:          amount,
		EvidenceType:        "ticket",
		OccurrenceStatus:    "unconfirmed",
		TimeSource:          "validity_window",
		RouteStatus:         "pending",
		RouteTimeEstimated:  true,
		RouteExternalNotice: routeExternalNotice,
	}
	if layout.network {
		journey.Coverage = model.CoverageNetwork
		journey.RouteStatus = model.RouteNotApplicable
		journey.RouteTimeEstimated = false
		journey.RouteExternalNotice = ""
	}
	if err := journey.ValidateStations(); err != nil {
		return model.Journey{}, 0, fmt.Errorf("unexpected ticket layout: %w", err)
	}
	role := roleTraveller
	switch {
	case layout.reservation:
		role = roleReservation
	case slices.ContainsFunc(strings.Split(lines[priceIndex-1], ","), isBicycleFare):
		role = roleBicycle
	}
	return journey, role, nil
}

// isBicycleFare matches the part of a fare line that makes it a bicycle
// ticket, as in "einfache Fahrt, Velo".
func isBicycleFare(part string) bool {
	return strings.EqualFold(strings.TrimSpace(part), "velo")
}

// ticketLayout is what the lines above a ticket's fare line mean.
type ticketLayout struct {
	product     string
	origin      string
	destination string
	via         []string
	// details are the lines a ticket prints between its product and its
	// route, such as the zones of a zone ticket or a reservation's train.
	details     []string
	seats       []string
	network     bool
	reservation bool
}

var birthDatePattern = regexp.MustCompile(`^\d{1,2}\.\d{1,2}\.\d{4}$`)

// onlineTicketLayout reads the lines between a ticket's section heading and
// its fare line. A personal ticket starts with the traveller's name and birth
// date, then the product, then the route if it has one:
//
//	Traveller Name
//	01.01.1990
//	Streckenbillett
//	Origin
//	via Station A - Station B   (only when the ticket names a route)
//	Destination
//
// A day pass stops after the product. A zone ticket prints its zones and
// "Ihre Wahl:" before the route the traveller chose. A reservation prints
// what it reserves and the train before the route:
//
//	Reservation
//	Veloplatzreservierung
//	IC 1234
//	Origin
//	Destination
//	Wagen 3                       (taken out as seats)
//
// The name and birth date are personal
// data and never leave this function. Lines are taken by what they are, not
// by their distance from the price: counting back from the price put the via
// line in the origin and, for a day pass, the birth date in the origin.
func onlineTicketLayout(head []string) (ticketLayout, error) {
	var layout ticketLayout
	rest := head
	header := findLine(head, birthDatePattern.MatchString)
	if header >= 0 {
		rest = head[header+1:]
	}
	kept := make([]string, 0, len(rest))
	for _, line := range rest {
		if seatPattern.MatchString(line) {
			layout.seats = append(layout.seats, line)
			continue
		}
		kept = append(kept, line)
	}
	rest = kept

	if choice := findLine(rest, isChoiceLine); header >= 0 && choice >= 1 {
		// The zones are priced for the route chosen, so the ticket keeps
		// that route even when it is a zone day pass.
		layout.product = rest[0]
		layout.details = append(layout.details, rest[1:choice]...)
		if err := layout.readRoute(rest[choice+1:]); err != nil {
			return layout, err
		}
		return layout, nil
	}
	if header >= 0 && len(rest) > 0 && reservationPattern.MatchString(rest[0]) {
		layout.reservation = true
		layout.product = rest[0]
		route := rest[1:]
		if len(route) > 2 && !isViaLine(route[0]) && !trainPattern.MatchString(route[0]) {
			// "Veloplatzreservierung", "Sitzplatzreservierung": what is
			// reserved names the product better than "Reservation".
			layout.product, route = route[0], route[1:]
		}
		for len(route) > 2 && trainPattern.MatchString(route[0]) {
			layout.details, route = append(layout.details, route[0]), route[1:]
		}
		if err := layout.readRoute(route); err != nil {
			return layout, err
		}
		return layout, nil
	}

	viaIndex := findLine(rest, isViaLine)
	switch {
	case viaIndex >= 0:
		if viaIndex == 0 || viaIndex+1 >= len(rest) {
			return layout, fmt.Errorf("via line without origin or destination")
		}
		layout.origin = rest[viaIndex-1]
		layout.via = SplitVia(rest[viaIndex])
		layout.destination = rest[viaIndex+1]
		if viaIndex >= 2 {
			layout.product = rest[viaIndex-2]
		}
	case header >= 0:
		if len(rest) == 0 {
			return layout, fmt.Errorf("ticket product not found")
		}
		layout.product = rest[0]
		switch route := rest[1:]; len(route) {
		case 0:
			layout.network = true
		case 2:
			layout.origin, layout.destination = route[0], route[1]
		default:
			if !IsNetworkProduct(layout.product) {
				return layout, fmt.Errorf("expected an origin and a destination after %q, found %d line(s)", layout.product, len(route))
			}
		}
	case len(rest) >= 1 && IsNetworkProduct(rest[len(rest)-1]):
		layout.product = rest[len(rest)-1]
		layout.network = true
	case len(rest) >= 2:
		layout.origin, layout.destination = rest[len(rest)-2], rest[len(rest)-1]
		if len(rest) >= 3 {
			layout.product = rest[len(rest)-3]
		}
	default:
		return layout, fmt.Errorf("ticket product or route not found")
	}
	if IsNetworkProduct(layout.product) {
		layout.network = true
	}
	if layout.network {
		layout.origin, layout.destination, layout.via = "", "", nil
	}
	return layout, nil
}

// readRoute reads the route lines after a product: an origin and a
// destination, with a via line between them when the ticket names one.
func (layout *ticketLayout) readRoute(route []string) error {
	switch {
	case len(route) == 3 && isViaLine(route[1]):
		layout.origin, layout.via, layout.destination = route[0], SplitVia(route[1]), route[2]
	case len(route) == 2 && !isViaLine(route[0]) && !isViaLine(route[1]):
		layout.origin, layout.destination = route[0], route[1]
	default:
		return fmt.Errorf("expected an origin and a destination after %q, found %d line(s)", layout.product, len(route))
	}
	return nil
}

// isChoiceLine matches "Ihre Wahl:", which a zone ticket prints before the
// route its zones were priced for.
func isChoiceLine(line string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(line), ":"), "ihre wahl")
}

var (
	// reservationPattern matches the product of a seat or bicycle-space
	// reservation.
	reservationPattern = regexp.MustCompile(`(?i)^(reservation|reservierung|réservation|prenotazione)$`)
	// trainPattern matches a train a reservation is for, such as "IC 1234"
	// or "IR2345"; a station name has no number.
	trainPattern = regexp.MustCompile(`^[A-Z]{1,4}\s?\d{1,5}$`)
)

func isViaLine(line string) bool {
	return strings.HasPrefix(strings.ToLower(line), "via ")
}

// seatPattern matches the carriage and place lines of a seat or bicycle
// reservation, such as "Wagen 3" and "Platz 88 Velohaken oben".
var seatPattern = regexp.MustCompile(`(?i)^(wagen|platz)\s+\d`)

// modeMarkerPattern matches the words a via line puts between stations to
// say a section is not by train, as in "via Spiez - BUS - Aeschi - BUS".
var modeMarkerPattern = regexp.MustCompile(`^[A-ZÄÖÜ]+$`)

// SplitVia turns a ticket's via line into its stations, in travel order.
func SplitVia(line string) []string {
	line = strings.TrimSpace(line)
	if isViaLine(line) {
		line = line[len("via "):]
	}
	stations := make([]string, 0)
	for _, part := range strings.Split(line, " - ") {
		part = strings.TrimSpace(part)
		if part == "" || modeMarkerPattern.MatchString(part) {
			continue
		}
		stations = append(stations, part)
	}
	return stations
}

var networkProductPattern = regexp.MustCompile(`(?i)(tageskarte|tagespass|tages-pass|uhr-pass|generalabonnement|^ga(\s|$)|^halbtax(-abo)?$|^halbtax-abonnement$)`)

// IsNetworkProduct tells whether a fare product is valid across a network
// or area for a period, without a route: Tageskarte zum Halbtax,
// Spartageskarte, Gemeinde-Tageskarte, a GA, and the like.
func IsNetworkProduct(product string) bool {
	return networkProductPattern.MatchString(strings.TrimSpace(product))
}

var dateTimePattern = regexp.MustCompile(`\d{2}\.\d{2}\.\d{4}\s+\d{2}:\d{2}`)

// onlineTicketValidity reads the first two timestamps after "Gültig:". A
// ticket bound to a train prints "Nur gültig für: IR 1234" in between.
func onlineTicketValidity(lines []string) (string, string, error) {
	validityIndex := findLine(lines, func(line string) bool {
		return strings.HasPrefix(strings.ToLower(line), "gültig:")
	})
	if validityIndex < 0 {
		return "", "", fmt.Errorf("ticket validity interval not found")
	}
	var stamps []string
	for index := validityIndex; index < len(lines) && index <= validityIndex+4 && len(stamps) < 2; index++ {
		stamps = append(stamps, dateTimePattern.FindAllString(lines[index], 2-len(stamps))...)
	}
	if len(stamps) < 2 {
		return "", "", fmt.Errorf("ticket validity interval not found")
	}
	validFrom, err := parseLocalDateTime(stamps[0])
	if err != nil {
		return "", "", fmt.Errorf("parse validity start: %w", err)
	}
	validTo, err := parseLocalDateTime(stamps[1])
	if err != nil {
		return "", "", fmt.Errorf("parse validity end: %w", err)
	}
	return validFrom, validTo, nil
}

var (
	travelClassPattern = regexp.MustCompile(`^\d\. Klasse$`)
	journeyTypePattern = regexp.MustCompile(`(?i)^(einfache fahrt|hin- und rückfahrt|retour)$`)
)

// splitFareLine reads "2. Klasse, einfache Fahrt, Halbtax-Abo". Any part may
// be missing: a bicycle ticket has no class, a supersaver no journey type.
func splitFareLine(line string) (travelClass, detail, reduction string) {
	var reductions []string
	for _, part := range strings.Split(line, ",") {
		part = strings.TrimSpace(part)
		switch {
		case part == "":
		case travelClass == "" && travelClassPattern.MatchString(part):
			travelClass = part
		case detail == "" && journeyTypePattern.MatchString(part):
			detail = part
		default:
			reductions = append(reductions, part)
		}
	}
	return travelClass, detail, strings.Join(reductions, ", ")
}

func nonEmpty(values ...string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			result = append(result, value)
		}
	}
	return result
}

func extractBodies(header textproto.MIMEHeader, body io.Reader) ([]string, []string, error) {
	reader, err := transferDecodedReader(header.Get("Content-Transfer-Encoding"), body)
	if err != nil {
		return nil, nil, err
	}
	mediaType, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || mediaType == "" {
		mediaType = "text/plain"
	}

	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return nil, nil, fmt.Errorf("multipart email has no boundary")
		}
		multipartReader := multipart.NewReader(reader, boundary)
		var plainParts, htmlParts []string
		for {
			part, partErr := multipartReader.NextPart()
			if partErr == io.EOF {
				break
			}
			if partErr != nil {
				return nil, nil, partErr
			}
			plain, rich, nestedErr := extractBodies(part.Header, part)
			part.Close()
			if nestedErr != nil {
				continue
			}
			plainParts = append(plainParts, plain...)
			htmlParts = append(htmlParts, rich...)
		}
		return plainParts, htmlParts, nil
	}

	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, nil, err
	}
	switch mediaType {
	case "text/plain":
		return []string{string(content)}, nil, nil
	case "text/html":
		return nil, []string{string(content)}, nil
	case "message/rfc822":
		nestedHeader, nestedBody, nestedErr := readMessage(content)
		if nestedErr != nil {
			return nil, nil, nestedErr
		}
		return extractBodies(nestedHeader, nestedBody)
	default:
		return nil, nil, nil
	}
}

func readMessage(raw []byte) (textproto.MIMEHeader, io.Reader, error) {
	reader := bufio.NewReader(bytes.NewReader(raw))
	header, err := textproto.NewReader(reader).ReadMIMEHeader()
	if err != nil {
		return nil, nil, err
	}
	return header, reader, nil
}

func transferDecodedReader(encoding string, body io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "quoted-printable":
		return quotedprintable.NewReader(body), nil
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, body), nil
	default:
		return body, nil
	}
}

func normalizedLines(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func inlineValue(lines []string, label string) string {
	for _, line := range lines {
		if strings.HasPrefix(line, label+" ") {
			return strings.TrimSpace(strings.TrimPrefix(line, label+" "))
		}
	}
	return ""
}

func valueAfter(lines []string, label string) string {
	for index, line := range lines {
		if line == label && index+1 < len(lines) {
			return lines[index+1]
		}
		if strings.HasPrefix(line, label+" ") {
			return strings.TrimSpace(strings.TrimPrefix(line, label+" "))
		}
	}
	return ""
}

func valueForLabel(lines []string, label string) string {
	for index, line := range lines {
		if line == label && index+1 < len(lines) {
			return lines[index+1]
		}
		if strings.HasPrefix(line, label) {
			value := strings.TrimSpace(strings.TrimPrefix(line, label))
			if value != "" {
				return value
			}
			if index+1 < len(lines) {
				return lines[index+1]
			}
		}
	}
	return ""
}

func indexOf(lines []string, expected string) int {
	return findLine(lines, func(line string) bool { return line == expected })
}

func findLine(lines []string, predicate func(string) bool) int {
	for index, line := range lines {
		if predicate(line) {
			return index
		}
	}
	return -1
}

func parseDate(value string) (string, error) {
	parsed, err := time.Parse("02.01.2006", strings.TrimSpace(value))
	if err != nil {
		return "", err
	}
	return parsed.Format("2006-01-02"), nil
}

func parseLocalDateTime(value string) (string, error) {
	location, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		return "", err
	}
	parsed, err := time.ParseInLocation("02.01.2006 15:04", strings.TrimSpace(value), location)
	if err != nil {
		return "", err
	}
	return parsed.Format(time.RFC3339), nil
}

func parseCHF(value string) (int64, error) {
	value = strings.TrimSpace(strings.TrimPrefix(value, "CHF"))
	value = strings.ReplaceAll(value, "'", "")
	amount, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, fmt.Errorf("parse CHF amount %q: %w", value, err)
	}
	return int64(amount*100 + 0.5), nil
}

var tagPattern = regexp.MustCompile(`<[^>]+>`)

func stripHTML(value string) string {
	value = strings.ReplaceAll(value, "<br>", "\n")
	value = strings.ReplaceAll(value, "<br/>", "\n")
	value = strings.ReplaceAll(value, "</p>", "\n")
	return html.UnescapeString(tagPattern.ReplaceAllString(value, " "))
}
