package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net/mail"
	"os"
	"path/filepath"
	"strings"

	"billett/internal/emailparse"
	"billett/internal/model"
	"billett/internal/store"
)

const MaxMessageBytes = 25 << 20

type Source struct {
	Kind string
	Name string
}

type Result struct {
	Ingestion model.Ingestion `json:"ingestion"`
	Journeys  []model.Journey `json:"journeys"`
	Created   int             `json:"createdCount"`
	// Updated and Requeued count stored journeys that Reparse changed and
	// sent back to route matching.
	Updated  int `json:"updatedCount,omitempty"`
	Requeued int `json:"requeuedCount,omitempty"`
}

type Service struct {
	Store         *store.Store
	RawArchiveDir string
}

func (s *Service) Import(ctx context.Context, raw []byte, source Source) (Result, error) {
	return s.ingest(ctx, raw, source, false)
}

// Reparse parses a message that may have been imported before with the
// current parser. Its stored journeys take the new values in place, keeping
// the owner's confirmations, notes and edits (store.ReparseJourney); tickets
// that failed to parse before are created.
func (s *Service) Reparse(ctx context.Context, raw []byte, source Source) (Result, error) {
	return s.ingest(ctx, raw, source, true)
}

func (s *Service) ingest(ctx context.Context, raw []byte, source Source, reparse bool) (Result, error) {
	if len(raw) == 0 {
		return Result{}, fmt.Errorf("email is empty")
	}
	if len(raw) > MaxMessageBytes {
		return Result{}, fmt.Errorf("email exceeds the 25 MiB ingestion limit")
	}
	if s.Store == nil {
		return Result{}, fmt.Errorf("ingestion store is required")
	}
	hash := sha256.Sum256(raw)
	sourceHash := hex.EncodeToString(hash[:])
	messageID, subject := messageMetadata(raw)
	ingestion, err := s.Store.BeginIngestion(ctx, model.Ingestion{
		SourceHash:    sourceHash,
		MessageID:     messageID,
		SourceKind:    normalizedSourceKind(source.Kind),
		SourceName:    source.Name,
		EmailSubject:  subject,
		ParserVersion: emailparse.ParserVersion,
	})
	if err != nil {
		return Result{}, err
	}

	rawArchived := ingestion.RawArchived
	if strings.TrimSpace(s.RawArchiveDir) != "" && !rawArchived {
		if err := archiveRawMessage(s.RawArchiveDir, sourceHash, raw); err != nil {
			finished, finishErr := s.Store.FinishIngestion(ctx, ingestion.ID, "failed", 0, 0, err.Error(), false)
			if finishErr == nil {
				ingestion = finished
			}
			return Result{Ingestion: ingestion}, fmt.Errorf("archive raw email: %w", err)
		}
		rawArchived = true
	}

	parsed, parseErr := emailparse.ParseAll(raw, source.Name)
	if parseErr != nil {
		status := "failed"
		if !emailparse.IsSupportedSubject(subject) || errors.Is(parseErr, emailparse.ErrNoTicket) {
			status = "rejected"
		}
		kept := 0
		if reparse {
			// Journeys stored from an earlier parse stay, and so does their count.
			kept = ingestion.CreatedCount
		}
		finished, finishErr := s.Store.FinishIngestion(ctx, ingestion.ID, status, 0, kept, parseErr.Error(), rawArchived)
		if finishErr != nil {
			return Result{Ingestion: ingestion}, fmt.Errorf("parse email: %v; save ingestion result: %w", parseErr, finishErr)
		}
		return Result{Ingestion: finished}, parseErr
	}

	stored := make([]model.Journey, 0, len(parsed))
	result := Result{}
	for _, journey := range parsed {
		journey.IngestionID = ingestion.ID
		var item model.Journey
		var created bool
		var storeErr error
		if reparse {
			var outcome store.ReparseOutcome
			outcome, storeErr = s.Store.ReparseJourney(ctx, journey)
			item, created = outcome.Journey, outcome.Created
			if outcome.Changed && !created {
				result.Updated++
			}
			if outcome.Requeued {
				result.Requeued++
			}
		} else {
			item, created, storeErr = s.Store.InsertJourney(ctx, journey)
		}
		if storeErr != nil {
			finished, _ := s.Store.FinishIngestion(ctx, ingestion.ID, "failed", len(parsed), result.Created, storeErr.Error(), rawArchived)
			result.Ingestion, result.Journeys = finished, stored
			return result, storeErr
		}
		if created {
			result.Created++
		}
		stored = append(stored, item)
	}
	result.Journeys = stored
	status := "imported"
	createdCount := result.Created
	if reparse {
		// The journeys an earlier attempt created still came from this
		// message.
		createdCount += ingestion.CreatedCount
	} else if result.Created == 0 {
		status = "duplicate"
	}
	finished, err := s.Store.FinishIngestion(ctx, ingestion.ID, status, len(stored), createdCount, "", rawArchived)
	if err != nil {
		result.Ingestion = ingestion
		return result, err
	}
	result.Ingestion = finished
	return result, nil
}

func messageMetadata(raw []byte) (string, string) {
	message, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return "", ""
	}
	subject := message.Header.Get("Subject")
	if decoded, err := new(mime.WordDecoder).DecodeHeader(subject); err == nil {
		subject = decoded
	}
	return strings.TrimSpace(message.Header.Get("Message-ID")), strings.TrimSpace(subject)
}

func normalizedSourceKind(value string) string {
	switch strings.TrimSpace(value) {
	case "browser", "gmail", "eml", "mbox":
		return strings.TrimSpace(value)
	default:
		return "unknown"
	}
}

func archiveRawMessage(directory, sourceHash string, raw []byte) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	destination := filepath.Join(directory, sourceHash+".eml")
	if _, err := os.Stat(destination); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".billett-raw-*")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(raw); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryName, destination)
}
