package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"billett/internal/emailparse"
	"billett/internal/model"
)

// migrateTicketRoutes adds the via stations, the ticket's coverage and the
// fields the owner edited, then repairs the two layouts parser version 2 got
// wrong. It counted lines back from the price, so on a ticket with a via line
// the origin field holds the via line and the product field the origin, and
// on a day pass the origin holds the traveller's birth date, the destination
// the product, and the product the traveller's name. Both repairs follow from
// those positions alone; parsing the emails again restores the products the
// repair cannot know.
func (s *Store) migrateTicketRoutes(ctx context.Context) error {
	columns := []struct {
		name       string
		definition string
	}{
		{name: "via", definition: "TEXT NOT NULL DEFAULT ''"},
		{name: "coverage", definition: "TEXT NOT NULL DEFAULT 'route'"},
		{name: "edited_fields", definition: "TEXT NOT NULL DEFAULT ''"},
	}
	for _, column := range columns {
		if err := s.ensureJourneyColumn(ctx, column.name, column.definition); err != nil {
			return err
		}
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, origin_name, destination_name, fare_product FROM journeys
WHERE evidence_type = 'ticket'`)
	if err != nil {
		return fmt.Errorf("read tickets to repair: %w", err)
	}
	type repair struct {
		id, origin, destination, product string
	}
	var repairs []repair
	for rows.Next() {
		var item repair
		if err := rows.Scan(&item.id, &item.origin, &item.destination, &item.product); err != nil {
			rows.Close()
			return fmt.Errorf("scan ticket to repair: %w", err)
		}
		repairs = append(repairs, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read tickets to repair: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, item := range repairs {
		switch {
		case looksLikeDate(item.origin):
			// The product moves back to its field; the name and birth date go.
			if _, err := s.db.ExecContext(ctx, `
UPDATE journeys
SET origin_name = '', destination_name = '', via = '', coverage = 'network',
    fare_product = ?, route_status = 'not_applicable', route_progress = 0,
    route_progress_message = '', route_provider = '', route_confidence = 0,
    route_summary = '', route_geojson = '', route_external_notice = '',
    route_cache_hits = 0, route_data_version = '', route_time_estimated = 0,
    updated_at = ?
WHERE id = ?`, item.destination, now, item.id); err != nil {
				return fmt.Errorf("repair day pass %s: %w", item.id, err)
			}
		case strings.HasPrefix(strings.ToLower(item.origin), "via ") && model.ValidateStationName(item.product) == nil:
			// The route built from the via line is wrong, so it is rebuilt.
			if _, err := s.db.ExecContext(ctx, `
UPDATE journeys
SET origin_name = ?, via = ?, fare_product = '', route_status = 'pending',
    route_progress = 0, route_progress_message = '', route_provider = '',
    route_confidence = 0, route_summary = '', route_geojson = '',
    route_data_version = '', updated_at = ?
WHERE id = ?`, item.product, encodeList(emailparse.SplitVia(item.origin)), now, item.id); err != nil {
				return fmt.Errorf("repair via ticket %s: %w", item.id, err)
			}
		}
	}
	return nil
}

func looksLikeDate(value string) bool {
	err := model.ValidateStationName(value)
	return err != nil && strings.Contains(err.Error(), "looks like a date")
}

// encodeList stores a list as a JSON array, and an empty one as ”.
func encodeList(values []string) string {
	if len(values) == 0 {
		return ""
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func decodeList(value string) []string {
	if value == "" {
		return nil
	}
	var values []string
	if json.Unmarshal([]byte(value), &values) != nil {
		return nil
	}
	return values
}

// Fields of a journey the owner can edit through JourneyPatch, as named in
// the API. Parsing the email again leaves an edited field alone.
const (
	fieldJourneyDate     = "journeyDate"
	fieldOriginName      = "originName"
	fieldDestinationName = "destinationName"
	fieldVia             = "via"
	fieldValidFrom       = "validFrom"
	fieldValidTo         = "validTo"
	fieldTimeSource      = "timeSource"
	fieldOccurrence      = "occurrenceStatus"
	fieldNotes           = "notes"
)

// ReparseOutcome says what ReparseJourney did with one parsed journey.
type ReparseOutcome struct {
	Journey model.Journey
	Created bool
	// Changed is true when a stored journey took new values.
	Changed bool
	// Requeued is true when its route went back to the route worker.
	Requeued bool
}

// ReparseJourney stores a journey parsed again from its source email. A
// journey not stored yet, because the email failed to parse before, is
// inserted. A stored one, found by source hash or message ID, takes the
// parsed values in place, except that the owner's confirmation, notes and
// every field in its EditedFields stay as they are. Its route is queued
// again when the route's inputs changed or it never had one.
func (s *Store) ReparseJourney(ctx context.Context, parsed model.Journey) (ReparseOutcome, error) {
	existing, found, err := s.findStored(ctx, parsed.SourceHash, parsed.MessageID)
	if err != nil {
		return ReparseOutcome{}, err
	}
	if !found {
		stored, created, err := s.InsertJourney(ctx, parsed)
		if err != nil {
			return ReparseOutcome{}, err
		}
		return ReparseOutcome{Journey: stored, Created: created, Changed: created}, nil
	}

	merged := existing
	merged.IngestionID = parsed.IngestionID
	merged.SourceFilename = parsed.SourceFilename
	merged.EmailSubject = parsed.EmailSubject
	merged.Sender = parsed.Sender
	merged.OrderNumber = parsed.OrderNumber
	merged.ReferenceNumber = parsed.ReferenceNumber
	merged.TravelClass = parsed.TravelClass
	merged.FareProduct = parsed.FareProduct
	merged.FareDetail = parsed.FareDetail
	merged.FareReduction = parsed.FareReduction
	merged.PaymentMethod = parsed.PaymentMethod
	merged.PriceCents = parsed.PriceCents
	merged.Currency = parsed.Currency
	merged.EvidenceType = parsed.EvidenceType
	merged.Coverage = parsed.Coverage
	if merged.Coverage == "" {
		merged.Coverage = model.CoverageRoute
	}
	edited := func(field string) bool { return slices.Contains(existing.EditedFields, field) }
	if !edited(fieldJourneyDate) {
		merged.JourneyDate = parsed.JourneyDate
	}
	if !edited(fieldOriginName) {
		merged.OriginName = parsed.OriginName
	}
	if !edited(fieldDestinationName) {
		merged.DestinationName = parsed.DestinationName
	}
	if !edited(fieldVia) {
		merged.Via = parsed.Via
	}
	if !edited(fieldValidFrom) {
		merged.ValidFrom = parsed.ValidFrom
	}
	if !edited(fieldValidTo) {
		merged.ValidTo = parsed.ValidTo
	}
	if !edited(fieldTimeSource) {
		merged.TimeSource = parsed.TimeSource
	}
	if merged.Coverage == model.CoverageNetwork {
		// A pass has no stations to keep: an edit to one was an edit of
		// what the old parser misread as a route.
		merged.OriginName, merged.DestinationName, merged.Via = "", "", nil
	}
	if err := merged.ValidateStations(); err != nil {
		return ReparseOutcome{}, err
	}

	routeInputsChanged := merged.Coverage != existing.Coverage ||
		merged.OriginName != existing.OriginName ||
		merged.DestinationName != existing.DestinationName ||
		!slices.Equal(merged.Via, existing.Via) ||
		merged.JourneyDate != existing.JourneyDate ||
		merged.ValidFrom != existing.ValidFrom ||
		merged.ValidTo != existing.ValidTo ||
		merged.TimeSource != existing.TimeSource
	routeMissing := existing.RouteStatus == "error" || existing.RouteStatus == "pending" ||
		existing.RouteStatus == model.RouteNotApplicable || len(existing.RouteGeoJSON) == 0
	busy := existing.RouteStatus == "queued" || existing.RouteStatus == "matching"

	outcome := ReparseOutcome{Changed: journeyValuesDiffer(existing, merged)}
	routeClause := ""
	switch {
	case merged.Coverage == model.CoverageNetwork:
		routeClause = `, route_status = 'not_applicable', route_progress = 0, route_progress_message = '',
    route_provider = '', route_confidence = 0, route_summary = '', route_geojson = '',
    route_external_notice = '', route_cache_hits = 0, route_data_version = '',
    route_time_estimated = 0`
	case (routeInputsChanged || routeMissing) && !busy:
		routeClause = `, route_status = 'queued', route_progress = 0,
    route_progress_message = 'Waiting for route matcher', route_provider = '',
    route_confidence = 0, route_summary = '', route_geojson = '', route_data_version = ''`
		if merged.RouteExternalNotice == "" {
			merged.RouteExternalNotice = parsed.RouteExternalNotice
		}
		outcome.Requeued = true
	}

	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.ExecContext(ctx, `
UPDATE journeys
SET ingestion_id = ?, source_filename = ?, email_subject = ?, sender = ?,
    order_number = ?, reference_number = ?, journey_date = ?, origin_name = ?,
    destination_name = ?, via = ?, coverage = ?, valid_from = ?, valid_to = ?,
    travel_class = ?, fare_product = ?, fare_detail = ?, fare_reduction = ?,
    payment_method = ?, price_cents = ?, currency = ?, evidence_type = ?,
    time_source = ?, route_external_notice = ?, updated_at = ?`+routeClause+`
WHERE id = ?`,
		merged.IngestionID, merged.SourceFilename, merged.EmailSubject, merged.Sender,
		merged.OrderNumber, merged.ReferenceNumber, merged.JourneyDate, merged.OriginName,
		merged.DestinationName, encodeList(merged.Via), merged.Coverage, merged.ValidFrom, merged.ValidTo,
		merged.TravelClass, merged.FareProduct, merged.FareDetail, merged.FareReduction,
		merged.PaymentMethod, merged.PriceCents, merged.Currency, merged.EvidenceType,
		merged.TimeSource, merged.RouteExternalNotice, now, existing.ID)
	if err != nil {
		return ReparseOutcome{}, fmt.Errorf("update reparsed journey: %w", err)
	}
	stored, err := s.GetJourney(ctx, existing.ID)
	if err != nil {
		return ReparseOutcome{}, err
	}
	outcome.Journey = stored
	return outcome, nil
}

// journeyValuesDiffer compares what parsing decides, not where the email
// came from this time.
func journeyValuesDiffer(before, after model.Journey) bool {
	before.IngestionID, after.IngestionID = "", ""
	before.SourceFilename, after.SourceFilename = "", ""
	left, _ := json.Marshal(before)
	right, _ := json.Marshal(after)
	return string(left) != string(right)
}

func (s *Store) findStored(ctx context.Context, sourceHash, messageID string) (model.Journey, bool, error) {
	row := s.db.QueryRowContext(ctx, selectColumns+`
 WHERE source_hash = ? OR (? <> '' AND message_id = ?)
 ORDER BY CASE WHEN source_hash = ? THEN 0 ELSE 1 END
 LIMIT 1`, sourceHash, messageID, messageID, sourceHash)
	journey, err := scanJourney(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Journey{}, false, nil
	}
	if err != nil {
		return model.Journey{}, false, fmt.Errorf("find stored journey: %w", err)
	}
	return journey, true, nil
}
