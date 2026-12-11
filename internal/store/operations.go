package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"billett/internal/model"
)

func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	return nil
}

func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var version int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

func (s *Store) BeginIngestion(ctx context.Context, ingestion model.Ingestion) (model.Ingestion, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	if ingestion.ID == "" {
		ingestion.ID = newID()
	}
	if ingestion.Status == "" {
		ingestion.Status = "processing"
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO ingestions (
    id, source_hash, message_id, source_kind, source_name, email_subject,
    status, parser_version, journey_count, created_count, error, raw_archived,
    attempt_count, first_received_at, last_attempt_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, '', 0, 1, ?, ?)
ON CONFLICT(source_hash) DO UPDATE SET
    message_id = CASE WHEN excluded.message_id <> '' THEN excluded.message_id ELSE ingestions.message_id END,
    source_kind = excluded.source_kind,
    source_name = excluded.source_name,
    email_subject = CASE WHEN excluded.email_subject <> '' THEN excluded.email_subject ELSE ingestions.email_subject END,
    status = 'processing',
    parser_version = excluded.parser_version,
    error = '',
    attempt_count = ingestions.attempt_count + 1,
    last_attempt_at = excluded.last_attempt_at
`, ingestion.ID, ingestion.SourceHash, ingestion.MessageID, ingestion.SourceKind,
		ingestion.SourceName, ingestion.EmailSubject, ingestion.Status, ingestion.ParserVersion, now, now)
	if err != nil {
		return model.Ingestion{}, fmt.Errorf("begin ingestion: %w", err)
	}
	return s.GetIngestionByHash(ctx, ingestion.SourceHash)
}

func (s *Store) FinishIngestion(ctx context.Context, id, status string, journeyCount, createdCount int, detail string, rawArchived bool) (model.Ingestion, error) {
	result, err := s.db.ExecContext(ctx, `
UPDATE ingestions
SET status = ?, journey_count = ?, created_count = ?, error = ?, raw_archived = ?
WHERE id = ?
`, status, journeyCount, createdCount, detail, rawArchived, id)
	if err != nil {
		return model.Ingestion{}, fmt.Errorf("finish ingestion: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return model.Ingestion{}, fmt.Errorf("read ingestion update result: %w", err)
	}
	if rows != 1 {
		return model.Ingestion{}, fmt.Errorf("ingestion not found")
	}
	return s.GetIngestion(ctx, id)
}

func (s *Store) GetIngestion(ctx context.Context, id string) (model.Ingestion, error) {
	return scanIngestion(s.db.QueryRowContext(ctx, ingestionColumns+` WHERE id = ?`, id))
}

func (s *Store) GetIngestionByHash(ctx context.Context, sourceHash string) (model.Ingestion, error) {
	return scanIngestion(s.db.QueryRowContext(ctx, ingestionColumns+` WHERE source_hash = ?`, sourceHash))
}

func (s *Store) ListIngestions(ctx context.Context, limit int) ([]model.Ingestion, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, ingestionColumns+` ORDER BY last_attempt_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list ingestions: %w", err)
	}
	defer rows.Close()
	result := make([]model.Ingestion, 0)
	for rows.Next() {
		item, scanErr := scanIngestion(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ingestions: %w", err)
	}
	return result, nil
}

func (s *Store) IngestionSummary(ctx context.Context) (model.IngestionSummary, error) {
	var summary model.IngestionSummary
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*),
       COALESCE(SUM(CASE WHEN status = 'imported' THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN status = 'duplicate' THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN status = 'rejected' THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(created_count), 0)
FROM ingestions
`).Scan(&summary.Total, &summary.Imported, &summary.Duplicates, &summary.Rejected, &summary.Failed, &summary.Journeys)
	if err != nil {
		return model.IngestionSummary{}, fmt.Errorf("summarize ingestions: %w", err)
	}
	return summary, nil
}

const ingestionColumns = `
SELECT id, source_hash, message_id, source_kind, source_name, email_subject,
       status, parser_version, journey_count, created_count, error, raw_archived,
       attempt_count, first_received_at, last_attempt_at
FROM ingestions`

func scanIngestion(row scanner) (model.Ingestion, error) {
	var ingestion model.Ingestion
	err := row.Scan(&ingestion.ID, &ingestion.SourceHash, &ingestion.MessageID,
		&ingestion.SourceKind, &ingestion.SourceName, &ingestion.EmailSubject,
		&ingestion.Status, &ingestion.ParserVersion, &ingestion.JourneyCount,
		&ingestion.CreatedCount, &ingestion.Error, &ingestion.RawArchived,
		&ingestion.AttemptCount, &ingestion.FirstReceivedAt, &ingestion.LastAttemptAt)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Ingestion{}, fmt.Errorf("ingestion not found")
	}
	if err != nil {
		return model.Ingestion{}, fmt.Errorf("scan ingestion: %w", err)
	}
	return ingestion, nil
}

// PolledMessageSeen reports whether a poller has already handed the
// message with this mailbox-specific ID to ingestion.
func (s *Store) PolledMessageSeen(ctx context.Context, source, externalID string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM polled_messages WHERE source = ? AND external_id = ?`,
		source, externalID,
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("look up polled message: %w", err)
	}
	return count > 0, nil
}

func (s *Store) MarkPolledMessage(ctx context.Context, source, externalID, ingestionID string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO polled_messages (source, external_id, ingestion_id, seen_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(source, external_id) DO UPDATE SET ingestion_id = excluded.ingestion_id
`, source, externalID, ingestionID, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("record polled message: %w", err)
	}
	return nil
}

// GmailGrant returns the refresh token the dashboard's consent flow stored,
// if there is one.
func (s *Store) GmailGrant(ctx context.Context) (model.GmailGrant, bool, error) {
	var grant model.GmailGrant
	var connectedAt string
	err := s.db.QueryRowContext(ctx,
		`SELECT client_id, refresh_token, connected_at FROM gmail_grant WHERE id = 1`,
	).Scan(&grant.ClientID, &grant.RefreshToken, &connectedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return model.GmailGrant{}, false, nil
	}
	if err != nil {
		return model.GmailGrant{}, false, fmt.Errorf("read Gmail grant: %w", err)
	}
	if grant.ConnectedAt, err = time.Parse(time.RFC3339, connectedAt); err != nil {
		return model.GmailGrant{}, false, fmt.Errorf("read Gmail grant: connected_at: %w", err)
	}
	return grant, true, nil
}

// SaveGmailGrant replaces the stored grant: a new consent supersedes the
// old one, whichever account it was for.
func (s *Store) SaveGmailGrant(ctx context.Context, grant model.GmailGrant) error {
	if grant.ClientID == "" || grant.RefreshToken == "" {
		return fmt.Errorf("a Gmail grant needs a client ID and a refresh token")
	}
	if grant.ConnectedAt.IsZero() {
		grant.ConnectedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO gmail_grant (id, client_id, refresh_token, connected_at)
VALUES (1, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    client_id = excluded.client_id,
    refresh_token = excluded.refresh_token,
    connected_at = excluded.connected_at
`, grant.ClientID, grant.RefreshToken, grant.ConnectedAt.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("save Gmail grant: %w", err)
	}
	return nil
}

func (s *Store) PatchJourney(ctx context.Context, id string, patch model.JourneyPatch) (model.Journey, error) {
	journeys, err := s.PatchJourneys(ctx, []model.JourneyUpdate{{ID: id, JourneyPatch: patch}})
	if err != nil {
		return model.Journey{}, err
	}
	return journeys[0], nil
}

// MaxBulkJourneys caps one bulk update. It is far above a month of tickets,
// and keeps a single transaction short.
const MaxBulkJourneys = 500

// PatchJourneys applies every update in one transaction, so a bulk confirm
// either lands whole or not at all, and an undo restores all of it. A route
// is rebuilt only when an update changes what the matcher reads: confirming
// or excluding a journey, or editing its notes, keeps the route it has.
func (s *Store) PatchJourneys(ctx context.Context, updates []model.JourneyUpdate) ([]model.Journey, error) {
	if len(updates) == 0 {
		return nil, fmt.Errorf("no journeys to update")
	}
	if len(updates) > MaxBulkJourneys {
		return nil, fmt.Errorf("at most %d journeys can be updated at once", MaxBulkJourneys)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin journey update: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	for _, update := range updates {
		current, err := scanJourney(tx.QueryRowContext(ctx, selectColumns+` WHERE id = ?`, update.ID))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("journey %s not found", update.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("read journey %s: %w", update.ID, err)
		}
		next, err := applyJourneyPatch(current, update.JourneyPatch)
		if err != nil {
			if len(updates) == 1 {
				return nil, err
			}
			return nil, fmt.Errorf("journey %s: %w", update.ID, err)
		}
		next.EditedFields = editedFields(current, next)
		switch {
		case routeInputsChanged(current, next) && model.HasOwnRoute(next.Coverage):
			_, err = tx.ExecContext(ctx, `
UPDATE journeys
SET journey_date = ?, origin_name = ?, destination_name = ?, via = ?, valid_from = ?, valid_to = ?,
    occurrence_status = ?, time_source = ?, notes = ?, edited_fields = ?,
    route_status = 'queued', route_progress = 0,
    route_progress_message = 'Waiting for route matcher', route_geojson = '',
    route_provider = '', route_summary = '', route_confidence = 0,
    route_data_version = '', updated_at = ?
WHERE id = ?
`, next.JourneyDate, next.OriginName, next.DestinationName, encodeList(next.Via), next.ValidFrom,
				next.ValidTo, next.OccurrenceStatus, next.TimeSource, next.Notes,
				encodeList(next.EditedFields), now, update.ID)
		case routeInputsChanged(current, next):
			// A pass or a supplement has no route of its own to rebuild.
			_, err = tx.ExecContext(ctx, `
UPDATE journeys
SET journey_date = ?, origin_name = ?, destination_name = ?, via = ?, valid_from = ?, valid_to = ?,
    occurrence_status = ?, time_source = ?, notes = ?, edited_fields = ?, updated_at = ?
WHERE id = ?
`, next.JourneyDate, next.OriginName, next.DestinationName, encodeList(next.Via), next.ValidFrom,
				next.ValidTo, next.OccurrenceStatus, next.TimeSource, next.Notes,
				encodeList(next.EditedFields), now, update.ID)
		default:
			_, err = tx.ExecContext(ctx, `
UPDATE journeys
SET occurrence_status = ?, notes = ?, edited_fields = ?, updated_at = ?
WHERE id = ?
`, next.OccurrenceStatus, next.Notes, encodeList(next.EditedFields), now, update.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("update journey %s: %w", update.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit journey update: %w", err)
	}
	result := make([]model.Journey, 0, len(updates))
	for _, update := range updates {
		journey, err := s.GetJourney(ctx, update.ID)
		if err != nil {
			return nil, err
		}
		result = append(result, journey)
	}
	return result, nil
}

// routeInputsChanged tells whether the route matcher would see a different
// journey: the stations, the date, the times or what the times mean.
func routeInputsChanged(before, after model.Journey) bool {
	return before.JourneyDate != after.JourneyDate ||
		before.OriginName != after.OriginName ||
		before.DestinationName != after.DestinationName ||
		!slices.Equal(before.Via, after.Via) ||
		before.TimeSource != after.TimeSource ||
		!sameInstant(before.ValidFrom, after.ValidFrom) ||
		!sameInstant(before.ValidTo, after.ValidTo)
}

// sameInstant compares timestamps by the moment they name, since the
// dashboard sends UTC while receipts are stored with the Swiss offset.
func sameInstant(left, right string) bool {
	if left == right {
		return true
	}
	leftTime, leftErr := time.Parse(time.RFC3339, left)
	rightTime, rightErr := time.Parse(time.RFC3339, right)
	return leftErr == nil && rightErr == nil && leftTime.Equal(rightTime)
}

func applyJourneyPatch(journey model.Journey, patch model.JourneyPatch) (model.Journey, error) {
	if patch.JourneyDate != nil {
		if _, err := time.Parse("2006-01-02", *patch.JourneyDate); err != nil {
			return model.Journey{}, fmt.Errorf("journeyDate must use YYYY-MM-DD")
		}
		journey.JourneyDate = *patch.JourneyDate
	}
	if patch.OriginName != nil {
		journey.OriginName = strings.TrimSpace(*patch.OriginName)
	}
	if patch.DestinationName != nil {
		journey.DestinationName = strings.TrimSpace(*patch.DestinationName)
	}
	if patch.Via != nil {
		journey.Via = nil
		for _, station := range *patch.Via {
			if station = strings.TrimSpace(station); station != "" {
				journey.Via = append(journey.Via, station)
			}
		}
	}
	if journey.Coverage == model.CoverageNetwork {
		if journey.OriginName != "" || journey.DestinationName != "" || len(journey.Via) > 0 {
			return model.Journey{}, fmt.Errorf("%s is valid without a fixed route and takes no stations", journey.FareProduct)
		}
	} else if journey.OriginName == "" || journey.DestinationName == "" {
		return model.Journey{}, fmt.Errorf("originName and destinationName are required")
	}
	// Only a patch that touches the stations answers for them: a row an
	// older parser stored with a wrong station can still be confirmed.
	if patch.OriginName != nil || patch.DestinationName != nil || patch.Via != nil {
		if err := journey.ValidateStations(); err != nil {
			return model.Journey{}, err
		}
	}
	if patch.ValidFrom != nil {
		journey.ValidFrom = *patch.ValidFrom
	}
	if patch.ValidTo != nil {
		journey.ValidTo = *patch.ValidTo
	}
	start, startErr := time.Parse(time.RFC3339, journey.ValidFrom)
	end, endErr := time.Parse(time.RFC3339, journey.ValidTo)
	if startErr != nil || endErr != nil || !end.After(start) {
		return model.Journey{}, fmt.Errorf("validFrom and validTo must be RFC3339 values with validTo after validFrom")
	}
	if patch.OccurrenceStatus != nil {
		switch *patch.OccurrenceStatus {
		case "confirmed", "unconfirmed", "excluded":
			journey.OccurrenceStatus = *patch.OccurrenceStatus
		default:
			return model.Journey{}, fmt.Errorf("occurrenceStatus must be confirmed, unconfirmed, or excluded")
		}
	}
	if patch.TimeSource != nil {
		switch *patch.TimeSource {
		case "recorded", "validity_window", "user_supplied", "timetable_estimate":
			journey.TimeSource = *patch.TimeSource
		default:
			return model.Journey{}, fmt.Errorf("unsupported timeSource")
		}
	}
	if patch.Notes != nil {
		journey.Notes = strings.TrimSpace(*patch.Notes)
		if len(journey.Notes) > 2000 {
			return model.Journey{}, fmt.Errorf("notes must not exceed 2000 characters")
		}
	}
	return journey, nil
}

// editedFields adds the fields a patch changed to those the owner edited
// before, so parsing the email again keeps them. A field sent with its
// current value is not an edit.
func editedFields(before, after model.Journey) []string {
	fields := slices.Clone(before.EditedFields)
	mark := func(field string, changed bool) {
		if changed && !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	mark(fieldJourneyDate, before.JourneyDate != after.JourneyDate)
	mark(fieldOriginName, before.OriginName != after.OriginName)
	mark(fieldDestinationName, before.DestinationName != after.DestinationName)
	mark(fieldVia, !slices.Equal(before.Via, after.Via))
	mark(fieldValidFrom, !sameInstant(before.ValidFrom, after.ValidFrom))
	mark(fieldValidTo, !sameInstant(before.ValidTo, after.ValidTo))
	mark(fieldTimeSource, before.TimeSource != after.TimeSource)
	mark(fieldOccurrence, before.OccurrenceStatus != after.OccurrenceStatus)
	mark(fieldNotes, before.Notes != after.Notes)
	return fields
}

func (s *Store) DeleteJourney(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM journeys WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete journey: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read delete result: %w", err)
	}
	if rows != 1 {
		return fmt.Errorf("journey not found")
	}
	return nil
}

// FindComparableRoute finds a stored route on the same corridor: the same
// origin, destination and via stations, since a ticket via another station
// takes another line.
func (s *Store) FindComparableRoute(ctx context.Context, excludeID, origin, destination string, via []string) (model.RouteUpdate, bool, error) {
	var update model.RouteUpdate
	var geoJSON string
	var timeEstimated bool
	err := s.db.QueryRowContext(ctx, `
SELECT route_confidence, route_summary, route_geojson, route_data_version, route_time_estimated
FROM journeys
WHERE id <> ? AND lower(origin_name) = lower(?) AND lower(destination_name) = lower(?)
  AND lower(via) = lower(?)
  AND route_geojson <> '' AND route_status IN ('matched', 'ambiguous', 'estimated')
ORDER BY CASE route_status WHEN 'matched' THEN 0 WHEN 'ambiguous' THEN 1 ELSE 2 END,
         route_confidence DESC, journey_date DESC
LIMIT 1
`, excludeID, strings.TrimSpace(origin), strings.TrimSpace(destination), encodeList(via)).Scan(
		&update.Confidence, &update.Summary, &geoJSON, &update.DataVersion, &timeEstimated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.RouteUpdate{}, false, nil
	}
	if err != nil {
		return model.RouteUpdate{}, false, fmt.Errorf("find comparable route: %w", err)
	}
	update.GeoJSON = []byte(geoJSON)
	update.TimeEstimated = timeEstimated
	return update, true, nil
}

func (s *Store) Backup(ctx context.Context, destination string) error {
	if strings.TrimSpace(destination) == "" {
		return fmt.Errorf("backup destination is required")
	}
	databasePath, err := filepath.Abs(s.path)
	if err != nil {
		return fmt.Errorf("resolve database path: %w", err)
	}
	destinationPath, err := filepath.Abs(destination)
	if err != nil {
		return fmt.Errorf("resolve backup destination: %w", err)
	}
	if databasePath == destinationPath {
		return fmt.Errorf("backup destination must differ from the database path")
	}
	if _, err := os.Stat(destinationPath); err == nil {
		return fmt.Errorf("backup destination already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect backup destination: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(destinationPath), 0o700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, destinationPath); err != nil {
		return fmt.Errorf("create SQLite backup: %w", err)
	}
	if err := os.Chmod(destinationPath, 0o600); err != nil {
		return fmt.Errorf("secure backup permissions: %w", err)
	}
	return VerifyDatabase(destinationPath)
}

func VerifyDatabase(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("inspect database: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("database must be a non-empty regular file")
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve database path: %w", err)
	}
	databaseURL := &url.URL{Scheme: "file", Path: absolutePath, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", databaseURL.String())
	if err != nil {
		return fmt.Errorf("open database for verification: %w", err)
	}
	defer db.Close()
	var result string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&result); err != nil {
		return fmt.Errorf("run SQLite integrity check: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("SQLite integrity check returned %q", result)
	}
	var requiredTables int
	if err := db.QueryRow(`
SELECT COUNT(*) FROM sqlite_master
WHERE type = 'table' AND name IN ('journeys', 'schema_migrations')
`).Scan(&requiredTables); err != nil {
		return fmt.Errorf("inspect application schema: %w", err)
	}
	if requiredTables != 2 {
		return fmt.Errorf("database is not a billett database")
	}
	var schemaVersion int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&schemaVersion); err != nil {
		return fmt.Errorf("read database schema version: %w", err)
	}
	if schemaVersion < 1 || schemaVersion > CurrentSchemaVersion {
		return fmt.Errorf("unsupported billett schema version %d", schemaVersion)
	}
	return nil
}
