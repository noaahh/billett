package emailparse

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"regexp"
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

const ParserVersion = "3"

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
		journey, parseErr := parseEasyRideText(body)
		if parseErr != nil {
			return nil, parseErr
		}
		journeys = []model.Journey{journey}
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

func parseEasyRideText(body string) (model.Journey, error) {
	lines := normalizedLines(body)
	journeyLine := findLine(lines, func(line string) bool {
		return strings.HasPrefix(line, "Ihre Fahrt vom ")
	})
	if journeyLine < 0 || journeyLine+3 >= len(lines) {
		return model.Journey{}, fmt.Errorf("EasyRide journey block not found")
	}

	journeyDateRaw := strings.TrimPrefix(lines[journeyLine], "Ihre Fahrt vom ")
	journeyDate, err := parseDate(journeyDateRaw)
	if err != nil {
		return model.Journey{}, fmt.Errorf("parse journey date: %w", err)
	}
	if !strings.HasPrefix(lines[journeyLine+1], "Reise von ") || !strings.HasPrefix(lines[journeyLine+2], "nach ") {
		return model.Journey{}, fmt.Errorf("EasyRide origin or destination not found")
	}

	validFrom, validTo := "", ""
	for _, line := range lines {
		matches := validityPattern.FindStringSubmatch(line)
		if len(matches) != 3 {
			continue
		}
		validFrom, err = parseLocalDateTime(matches[1])
		if err != nil {
			return model.Journey{}, fmt.Errorf("parse validity start: %w", err)
		}
		validTo, err = parseLocalDateTime(matches[2])
		if err != nil {
			return model.Journey{}, fmt.Errorf("parse validity end: %w", err)
		}
		break
	}
	if validFrom == "" || validTo == "" {
		return model.Journey{}, fmt.Errorf("EasyRide validity interval not found")
	}

	amount, err := parseCHF(valueAfter(lines, "Betrag"))
	if err != nil {
		return model.Journey{}, err
	}

	articleIndex := indexOf(lines, "Artikel")
	fareProduct, fareDetail := "", ""
	if articleIndex >= 0 && articleIndex+1 < len(lines) {
		fareProduct = lines[articleIndex+1]
		if articleIndex+2 < len(lines) && !strings.HasPrefix(lines[articleIndex+2], "Referenznummer") {
			fareDetail = lines[articleIndex+2]
		}
	}

	reference := ""
	for _, line := range lines {
		if strings.HasPrefix(line, "Referenznummer ") {
			reference = strings.TrimSpace(strings.TrimPrefix(line, "Referenznummer "))
			break
		}
	}

	journey := model.Journey{
		OrderNumber:         inlineValue(lines, "Bestellnummer"),
		ReferenceNumber:     reference,
		JourneyDate:         journeyDate,
		OriginName:          strings.TrimSpace(strings.TrimPrefix(lines[journeyLine+1], "Reise von ")),
		DestinationName:     strings.TrimSpace(strings.TrimPrefix(lines[journeyLine+2], "nach ")),
		Coverage:            model.CoverageRoute,
		ValidFrom:           validFrom,
		ValidTo:             validTo,
		TravelClass:         strings.TrimSpace(strings.TrimPrefix(lines[journeyLine+3], "Klasse ")),
		FareProduct:         fareProduct,
		FareDetail:          fareDetail,
		FareReduction:       valueAfter(lines, "Tarif"),
		PaymentMethod:       valueAfter(lines, "Zahlungsmittel"),
		PriceCents:          amount,
		EvidenceType:        "observed",
		OccurrenceStatus:    "confirmed",
		TimeSource:          "recorded",
		RouteStatus:         "pending",
		RouteExternalNotice: routeExternalNotice,
	}
	if err := journey.ValidateStations(); err != nil {
		return model.Journey{}, fmt.Errorf("unexpected EasyRide layout: %w", err)
	}
	return journey, nil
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
		return nil, fmt.Errorf("online purchase ticket block not found")
	}

	journeys := make([]model.Journey, 0, len(sectionStarts))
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
		journey, err := parseOnlineTicketBlock(lines[start+1 : end])
		if err != nil {
			return nil, fmt.Errorf("parse online ticket %d: %w", ticketIndex+1, err)
		}
		journeys = append(journeys, journey)
	}
	return journeys, nil
}

func parseOnlineTicketBlock(lines []string) (model.Journey, error) {
	priceIndex := findLine(lines, func(line string) bool { return strings.HasPrefix(line, "CHF ") })
	if priceIndex < 2 {
		return model.Journey{}, fmt.Errorf("ticket product, route, or price not found")
	}
	amount, err := parseCHF(lines[priceIndex])
	if err != nil {
		return model.Journey{}, err
	}

	validFrom, validTo, err := onlineTicketValidity(lines)
	if err != nil {
		return model.Journey{}, err
	}

	layout, err := onlineTicketLayout(lines[:priceIndex-1])
	if err != nil {
		return model.Journey{}, err
	}
	travelClass, fareDetail, fareReduction := splitFareLine(lines[priceIndex-1])
	if len(layout.seats) > 0 {
		fareDetail = strings.Join(append(nonEmpty(fareDetail), layout.seats...), ", ")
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
		return model.Journey{}, fmt.Errorf("unexpected ticket layout: %w", err)
	}
	return journey, nil
}

// ticketLayout is what the lines above a ticket's fare line mean.
type ticketLayout struct {
	product     string
	origin      string
	destination string
	via         []string
	seats       []string
	network     bool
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
// A day pass stops after the product. The name and birth date are personal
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
