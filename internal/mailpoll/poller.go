// Package mailpoll pulls receipt emails from a mailbox into ingestion.
// It reads only: it never marks, moves or deletes a message, and keeps its
// own ledger of the messages it has already handed over.
package mailpoll

import (
	"context"
	"fmt"
	"slices"
	"time"

	"billett/internal/ingest"
	"billett/internal/store"
)

// DefaultQuery finds both supported receipt kinds from SBB senders. It is
// a Gmail search; braces mean OR.
const DefaultQuery = `from:sbb.ch {subject:"EasyRide Kaufquittung" subject:"Ihr Online-Kauf bei der SBB"}`

type Mailbox interface {
	// List returns the IDs of the messages matching a search query.
	List(ctx context.Context, query string) ([]string, error)
	// Raw returns one complete RFC 5322 message.
	Raw(ctx context.Context, id string) ([]byte, error)
}

type Poller struct {
	Mailbox  Mailbox
	Store    *store.Store
	Ingester *ingest.Service
	// Source names the mailbox in the polled-message ledger and the
	// ingestion source kind, such as "gmail".
	Source string
	Query  string
	// Lookback is how far back each scheduled pass searches. Messages
	// already in the ledger are skipped, so a long window costs one list
	// call and makes up for downtime.
	Lookback time.Duration
}

type Report struct {
	Matched  int `json:"matched"`
	New      int `json:"new"`
	Imported int `json:"imported"`
	Journeys int `json:"journeys"`
	Rejected int `json:"rejected"`
	// Reparsed, Updated and Requeued count, for ReparseSince, the messages
	// parsed again without error, the stored journeys that changed, and
	// those whose route went back to route matching.
	Reparsed int `json:"reparsed,omitempty"`
	Updated  int `json:"updated,omitempty"`
	Requeued int `json:"requeued,omitempty"`
}

// Poll runs one pass over the lookback window.
func (p *Poller) Poll(ctx context.Context) (Report, error) {
	return p.PollSince(ctx, time.Now().Add(-p.Lookback))
}

// PollSince runs one pass over every matching message received after since.
// A message whose import reached an outcome in the ingestion ledger
// (imported, duplicate, rejected or failed) is not fetched again; a failure
// before that, such as a network error, ends the pass and the next pass
// retries the message.
func (p *Poller) PollSince(ctx context.Context, since time.Time) (Report, error) {
	return p.pass(ctx, since, false)
}

// ReparseSince fetches every matching message received after since again,
// handled before or not, and parses it with the current parser. Stored
// journeys are updated in place and keep the owner's edits and
// confirmations; see ingest.Service.Reparse. It is for after a parser fix,
// when the mailbox is the only copy of the receipts.
func (p *Poller) ReparseSince(ctx context.Context, since time.Time) (Report, error) {
	return p.pass(ctx, since, true)
}

func (p *Poller) pass(ctx context.Context, since time.Time, reparse bool) (Report, error) {
	var report Report
	query := p.Query
	if query == "" {
		query = DefaultQuery
	}
	query = fmt.Sprintf("%s after:%d", query, since.Unix())
	ids, err := p.Mailbox.List(ctx, query)
	if err != nil {
		return report, err
	}
	report.Matched = len(ids)
	// The mailbox lists newest first; import in the order the mail arrived.
	slices.Reverse(ids)
	for _, id := range ids {
		seen, err := p.Store.PolledMessageSeen(ctx, p.Source, id)
		if err != nil {
			return report, err
		}
		if seen && !reparse {
			continue
		}
		if !seen {
			report.New++
		}
		raw, err := p.Mailbox.Raw(ctx, id)
		if err != nil {
			return report, err
		}
		source := ingest.Source{Kind: p.Source, Name: p.Source + "-" + id + ".eml"}
		var result ingest.Result
		var importErr error
		if reparse {
			result, importErr = p.Ingester.Reparse(ctx, raw, source)
		} else {
			result, importErr = p.Ingester.Import(ctx, raw, source)
		}
		if result.Ingestion.ID == "" {
			return report, fmt.Errorf("import %s message %s: %w", p.Source, id, importErr)
		}
		if err := p.Store.MarkPolledMessage(ctx, p.Source, id, result.Ingestion.ID); err != nil {
			return report, err
		}
		if importErr != nil {
			// The ledger shows it under "need review"; re-fetching it every
			// pass would not change the outcome.
			report.Rejected++
			continue
		}
		if reparse {
			report.Reparsed++
			report.Updated += result.Updated
			report.Requeued += result.Requeued
		}
		if result.Created > 0 {
			report.Imported++
			report.Journeys += result.Created
		}
	}
	return report, nil
}
