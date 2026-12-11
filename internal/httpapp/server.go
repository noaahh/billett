package httpapp

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"billett/internal/export"
	"billett/internal/gmail"
	"billett/internal/ingest"
	"billett/internal/mailpoll"
	"billett/internal/model"
	"billett/internal/routes"
	"billett/internal/store"
)

//go:embed web/*
var webFiles embed.FS

type Server struct {
	store        *store.Store
	ingester     *ingest.Service
	matcher      routeMatcher
	authUsername string
	authPassword string
	version      string
	logger       *log.Logger
	web          http.Handler
	routeWake    chan struct{}
	mailPoller   mailPoller
	pollInterval time.Duration
	pollWake     chan struct{}
	// mailMu keeps a reparse and a scheduled poll from fetching the same
	// messages at once.
	mailMu       sync.Mutex
	pollMu       sync.Mutex
	poll         pollStatus
	gmailGrants  gmailGrants
	gmailConsent *gmail.WebConsent
}

type Config struct {
	AuthUsername  string
	AuthPassword  string
	RawArchiveDir string
	Version       string
	// MailPoller, when set, runs every MailPollInterval while the server
	// does, so new journeys reach the route worker right away.
	MailPoller       mailPoller
	MailPollInterval time.Duration
	// GmailGrants tells which refresh token the poller uses, for the
	// connection state. Without it a configured poller counts as connected.
	GmailGrants gmailGrants
	// GmailConsent, when set, lets the dashboard reconnect Gmail through
	// Google's consent screen. It needs MailPoller.
	GmailConsent *gmail.WebConsent
}

type mailPoller interface {
	Poll(context.Context) (mailpoll.Report, error)
}

// mailReparser parses mail handled before again; *mailpoll.Poller is one.
type mailReparser interface {
	ReparseSince(context.Context, time.Time) (mailpoll.Report, error)
}

type gmailGrants interface {
	Current(context.Context) (gmail.Grant, error)
}

type pollStatus struct {
	startedAt     time.Time
	lastAttemptAt time.Time
	lastSuccessAt time.Time
	lastError     string
	lastReport    mailpoll.Report
}

type routeMatcher interface {
	MatchWithProgress(context.Context, model.Journey, routes.ProgressFunc) (model.RouteUpdate, error)
}

func New(store *store.Store, matcher routeMatcher, logger *log.Logger) (*Server, error) {
	return NewWithConfig(store, matcher, Config{}, logger)
}

func NewWithConfig(database *store.Store, matcher routeMatcher, config Config, logger *log.Logger) (*Server, error) {
	if (config.AuthUsername == "") != (config.AuthPassword == "") {
		return nil, fmt.Errorf("BILLETT_AUTH_USERNAME and BILLETT_AUTH_PASSWORD must be configured together")
	}
	if config.Version == "" {
		config.Version = "dev"
	}
	if config.MailPoller != nil && config.MailPollInterval <= 0 {
		return nil, fmt.Errorf("mail polling needs a positive interval")
	}
	if config.GmailConsent != nil && config.MailPoller == nil {
		return nil, fmt.Errorf("the Gmail consent flow needs mail polling")
	}
	staticFiles, err := fs.Sub(webFiles, "web")
	if err != nil {
		return nil, fmt.Errorf("open embedded web files: %w", err)
	}
	return &Server{
		store:        database,
		ingester:     &ingest.Service{Store: database, RawArchiveDir: config.RawArchiveDir},
		matcher:      matcher,
		authUsername: config.AuthUsername,
		authPassword: config.AuthPassword,
		version:      config.Version,
		logger:       logger,
		web:          http.FileServer(http.FS(staticFiles)),
		routeWake:    make(chan struct{}, 1),
		mailPoller:   config.MailPoller,
		pollInterval: config.MailPollInterval,
		pollWake:     make(chan struct{}, 1),
		gmailGrants:  config.GmailGrants,
		gmailConsent: config.GmailConsent,
	}, nil
}

func (s *Server) Start(ctx context.Context) error {
	if err := s.store.RequeueIncompleteRoutes(ctx); err != nil {
		return err
	}
	go s.runRouteWorker(ctx)
	s.wakeRouteWorker()
	if s.mailPoller != nil {
		s.pollMu.Lock()
		s.poll.startedAt = time.Now()
		s.pollMu.Unlock()
		go s.runMailPoller(ctx)
	}
	return nil
}

func (s *Server) runMailPoller(ctx context.Context) {
	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()
	for {
		s.pollMail(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.pollWake:
		}
	}
}

func (s *Server) wakeMailPoller() {
	select {
	case s.pollWake <- struct{}{}:
	default:
	}
}

func (s *Server) pollMail(ctx context.Context) {
	s.mailMu.Lock()
	report, err := s.mailPoller.Poll(ctx)
	s.mailMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, gmail.ErrNotConnected) {
		// Nothing to poll until the owner connects Gmail; the connection
		// state says so, and a log line every pass would not.
		s.queuePendingRoutes(ctx)
		return
	}
	now := time.Now()
	s.pollMu.Lock()
	s.poll.lastAttemptAt = now
	s.poll.lastReport = report
	if err != nil {
		s.poll.lastError = err.Error()
	} else {
		s.poll.lastError = ""
		s.poll.lastSuccessAt = now
	}
	s.pollMu.Unlock()
	if err != nil {
		s.logger.Printf("mail poll: %v", err)
	}
	if report.New > 0 {
		s.logger.Printf("mail poll: %d new message(s), %d journey(s) created, %d need review",
			report.New, report.Journeys, report.Rejected)
	}
	s.queuePendingRoutes(ctx)
}

// queuePendingRoutes also picks up journeys a command-line import stored
// meanwhile.
func (s *Server) queuePendingRoutes(ctx context.Context) {
	queued, queueErr := s.store.QueuePendingRoutes(ctx)
	if queueErr != nil {
		s.logger.Printf("queue pending routes: %v", queueErr)
	}
	if queued > 0 {
		s.wakeRouteWorker()
	}
}

// Gmail connection states the dashboard shows.
const (
	gmailOff            = "off"
	gmailNeverConnected = "never_connected"
	gmailConnected      = "connected"
	gmailFailing        = "failing"
)

// mailPollHealth reports the poller's state. Polling counts as stale when no
// pass succeeded for four intervals (at least an hour) since the server
// started or Gmail was last reconnected: typically a revoked Gmail grant,
// which needs a reconnect. Never having connected is not stale: there is
// nothing to poll yet.
func (s *Server) mailPollHealth(ctx context.Context) (map[string]any, bool) {
	reconnect := s.gmailConsent != nil
	if s.mailPoller == nil {
		return map[string]any{"configured": false, "state": gmailOff, "reconnectAvailable": false}, true
	}
	var grant gmail.Grant
	var grantErr error
	if s.gmailGrants != nil {
		grant, grantErr = s.gmailGrants.Current(ctx)
	}
	s.pollMu.Lock()
	status := s.poll
	s.pollMu.Unlock()

	state := gmailConnected
	lastError := status.lastError
	switch {
	case errors.Is(grantErr, gmail.ErrNotConnected):
		state = gmailNeverConnected
	case grantErr != nil:
		state = gmailFailing
		if lastError == "" {
			lastError = grantErr.Error()
		}
	case lastError != "":
		state = gmailFailing
	}

	staleAfter := max(4*s.pollInterval, time.Hour)
	reference := status.startedAt
	if status.lastSuccessAt.After(reference) {
		reference = status.lastSuccessAt
	}
	healthy := state == gmailNeverConnected || reference.IsZero() || time.Since(reference) <= staleAfter
	result := map[string]any{
		"configured":         true,
		"state":              state,
		"reconnectAvailable": reconnect,
		"interval":           s.pollInterval.String(),
		"healthy":            healthy,
		"lastReport":         status.lastReport,
	}
	if grant.Source != "" {
		result["grantSource"] = grant.Source
	}
	if !grant.ConnectedAt.IsZero() {
		result["connectedAt"] = grant.ConnectedAt.UTC().Format(time.RFC3339)
	}
	if !status.lastAttemptAt.IsZero() {
		result["lastAttemptAt"] = status.lastAttemptAt.UTC().Format(time.RFC3339)
	}
	if !status.lastSuccessAt.IsZero() {
		result["lastSuccessAt"] = status.lastSuccessAt.UTC().Format(time.RFC3339)
	}
	if lastError != "" {
		result["lastError"] = lastError
	}
	return result, healthy
}

func (s *Server) Handler() http.Handler {
	public := http.NewServeMux()
	public.HandleFunc("GET /api/health", s.health)
	protected := http.NewServeMux()
	protected.HandleFunc("GET /api/journeys", s.listJourneys)
	protected.HandleFunc("PATCH /api/journeys", s.patchJourneys)
	protected.HandleFunc("PATCH /api/journeys/{id}", s.patchJourney)
	protected.HandleFunc("GET /api/export", s.exportJourneys)
	protected.HandleFunc("DELETE /api/journeys/{id}", s.deleteJourney)
	protected.HandleFunc("POST /api/import", s.importUpload)
	protected.HandleFunc("GET /api/ingestions", s.listIngestions)
	protected.HandleFunc("POST /api/journeys/{id}/match-route", s.matchRoute)
	protected.HandleFunc("POST /api/routes/requeue", s.requeueRoutes)
	protected.HandleFunc("POST /api/gmail/reparse", s.reparseMail)
	protected.HandleFunc("POST /api/gmail/connect", s.beginGmailConsent)
	protected.HandleFunc("POST /api/gmail/poll", s.checkGmailNow)
	protected.HandleFunc("GET "+gmail.CallbackPath, s.finishGmailConsent)
	protected.HandleFunc("/", s.serveWeb)
	public.Handle("/", s.requireAuthentication(s.requireSameOrigin(protected)))
	return s.securityHeaders(s.logging(public))
}

func (s *Server) health(writer http.ResponseWriter, request *http.Request) {
	if err := s.store.Ping(request.Context()); err != nil {
		writeError(writer, http.StatusServiceUnavailable, err)
		return
	}
	schemaVersion, err := s.store.SchemaVersion(request.Context())
	if err != nil {
		writeError(writer, http.StatusServiceUnavailable, err)
		return
	}
	mailPolling, pollingHealthy := s.mailPollHealth(request.Context())
	status := http.StatusOK
	if !pollingHealthy {
		status = http.StatusServiceUnavailable
	}
	writeJSON(writer, status, map[string]any{
		"ok":                    pollingHealthy,
		"mailPolling":           mailPolling,
		"authenticationEnabled": s.authUsername != "",
		"schemaVersion":         schemaVersion,
		"version":               s.version,
	})
}

func (s *Server) listJourneys(writer http.ResponseWriter, request *http.Request) {
	journeys, err := s.store.ListJourneys(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"journeys": journeys})
}

func (s *Server) importUpload(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, ingest.MaxMessageBytes+(1<<20))
	if err := request.ParseMultipartForm(ingest.MaxMessageBytes); err != nil {
		writeError(writer, http.StatusBadRequest, fmt.Errorf("read upload: %w", err))
		return
	}
	file, header, err := request.FormFile("email")
	if err != nil {
		writeError(writer, http.StatusBadRequest, fmt.Errorf("email file is required"))
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(file)
	if err != nil {
		writeError(writer, http.StatusBadRequest, fmt.Errorf("read email file: %w", err))
		return
	}
	s.ingest(writer, request, raw, path.Base(header.Filename), "browser")
}

func (s *Server) ingest(writer http.ResponseWriter, request *http.Request, raw []byte, filename, sourceKind string) {
	result, err := s.ingester.Import(request.Context(), raw, ingest.Source{Kind: sourceKind, Name: filename})
	if err != nil {
		writeError(writer, http.StatusUnprocessableEntity, err)
		return
	}
	status := http.StatusOK
	storedJourneys := result.Journeys
	if result.Created > 0 {
		status = http.StatusCreated
		for index, journey := range storedJourneys {
			if journey.RouteStatus != "pending" {
				continue
			}
			queued, queueErr := s.store.QueueRoute(request.Context(), journey.ID)
			if queueErr != nil {
				writeError(writer, http.StatusInternalServerError, queueErr)
				return
			}
			storedJourneys[index] = queued
		}
	}
	if result.Created > 0 {
		s.wakeRouteWorker()
	}
	if len(storedJourneys) == 0 {
		writeError(writer, http.StatusUnprocessableEntity, fmt.Errorf("email contains no journeys"))
		return
	}
	writeJSON(writer, status, map[string]any{
		"created":      result.Created > 0,
		"createdCount": result.Created,
		"journey":      storedJourneys[0],
		"journeys":     storedJourneys,
		"ingestion":    result.Ingestion,
	})
}

func (s *Server) listIngestions(writer http.ResponseWriter, request *http.Request) {
	items, err := s.store.ListIngestions(request.Context(), 100)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, err)
		return
	}
	summary, err := s.store.IngestionSummary(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ingestions": items, "summary": summary})
}

func (s *Server) patchJourney(writer http.ResponseWriter, request *http.Request) {
	var patch model.JourneyPatch
	decoder := json.NewDecoder(io.LimitReader(request.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&patch); err != nil {
		writeError(writer, http.StatusBadRequest, fmt.Errorf("decode journey update: %w", err))
		return
	}
	journey, err := s.store.PatchJourney(request.Context(), request.PathValue("id"), patch)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err)
		return
	}
	s.wakeRouteWorker()
	writeJSON(writer, http.StatusOK, map[string]any{"journey": journey})
}

// patchJourneys applies a list of journey patches in one transaction, so the
// dashboard confirms or excludes a selection with one request, reports one
// result, and undoes it with one more. Each item is the body of
// PATCH /api/journeys/{id} plus the journey's id.
func (s *Server) patchJourneys(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Journeys []model.JourneyUpdate `json:"journeys"`
	}
	decoder := json.NewDecoder(io.LimitReader(request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeError(writer, http.StatusBadRequest, fmt.Errorf("decode journey updates: %w", err))
		return
	}
	journeys, err := s.store.PatchJourneys(request.Context(), body.Journeys)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err)
		return
	}
	s.wakeRouteWorker()
	writeJSON(writer, http.StatusOK, map[string]any{"journeys": journeys})
}

// exportJourneys downloads the whole journey log, as `billett export` writes
// it.
func (s *Server) exportJourneys(writer http.ResponseWriter, request *http.Request) {
	format := request.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if !export.Supported(format) {
		writeError(writer, http.StatusBadRequest, fmt.Errorf("format must be json, csv, or geojson"))
		return
	}
	journeys, err := s.store.ListJourneys(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, err)
		return
	}
	filename := fmt.Sprintf("billett-journeys-%s.%s", time.Now().Format("2006-01-02"), format)
	writer.Header().Set("Content-Type", export.ContentType(format))
	writer.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	if err := export.Write(writer, format, journeys); err != nil {
		s.logger.Printf("export journeys: %v", err)
	}
}

// checkGmailNow runs a polling pass right away instead of waiting for the
// interval. Passes skip messages they already handled, so asking twice is
// harmless.
func (s *Server) checkGmailNow(writer http.ResponseWriter, _ *http.Request) {
	if s.mailPoller == nil {
		writeError(writer, http.StatusConflict, fmt.Errorf("Gmail polling is not configured"))
		return
	}
	s.wakeMailPoller()
	writeJSON(writer, http.StatusAccepted, map[string]any{"checking": true})
}

func (s *Server) deleteJourney(writer http.ResponseWriter, request *http.Request) {
	if request.Header.Get("X-Billett-Confirm-Delete") != "delete" {
		writeError(writer, http.StatusPreconditionFailed, fmt.Errorf("set X-Billett-Confirm-Delete to delete"))
		return
	}
	if err := s.store.DeleteJourney(request.Context(), request.PathValue("id")); err != nil {
		writeError(writer, http.StatusNotFound, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (s *Server) matchRoute(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if _, err := s.store.GetJourney(request.Context(), id); err != nil {
		writeError(writer, http.StatusNotFound, err)
		return
	}
	journey, err := s.store.QueueRoute(request.Context(), id)
	if errors.Is(err, store.ErrNoFixedRoute) {
		writeError(writer, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeError(writer, http.StatusInternalServerError, err)
		return
	}
	s.wakeRouteWorker()
	writeJSON(writer, http.StatusAccepted, map[string]any{"journey": journey})
}

// requeueRoutes queues failed and never-built routes, or every route with
// scope=all, for the background worker and answers right away. Journeys
// already waiting are left alone, so a second click queues nothing new.
func (s *Server) requeueRoutes(writer http.ResponseWriter, request *http.Request) {
	scope := request.URL.Query().Get("scope")
	if scope == "" {
		scope = store.RequeueFailed
	}
	queued, err := s.store.RequeueRoutes(request.Context(), scope)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err)
		return
	}
	if queued > 0 {
		s.wakeRouteWorker()
	}
	active, err := s.store.ActiveRoutes(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, err)
		return
	}
	writeJSON(writer, http.StatusAccepted, map[string]any{"scope": scope, "queued": queued, "active": active})
}

// reparseMail fetches every receipt received on or after ?since=YYYY-MM-DD
// from Gmail again and parses it with the current parser, updating stored
// journeys in place and keeping the owner's edits and confirmations. It runs
// inside the service because the service holds the Gmail grant; changed
// routes go to the route worker. It answers when the pass is done.
func (s *Server) reparseMail(writer http.ResponseWriter, request *http.Request) {
	reparser, ok := s.mailPoller.(mailReparser)
	if !ok {
		writeError(writer, http.StatusConflict, fmt.Errorf("Gmail polling is not configured"))
		return
	}
	since, err := time.Parse("2006-01-02", request.URL.Query().Get("since"))
	if err != nil {
		writeError(writer, http.StatusBadRequest, fmt.Errorf("since must be the date of the oldest receipt to parse again, as YYYY-MM-DD"))
		return
	}
	// A mailbox of a few hundred receipts takes longer than the server's
	// write timeout.
	_ = http.NewResponseController(writer).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	s.mailMu.Lock()
	report, err := reparser.ReparseSince(request.Context(), since)
	s.mailMu.Unlock()
	if report.Requeued > 0 || report.Journeys > 0 {
		s.queuePendingRoutes(request.Context())
		s.wakeRouteWorker()
	}
	if err != nil {
		writeJSON(writer, http.StatusBadGateway, map[string]any{"error": err.Error(), "report": report})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"since": since.Format("2006-01-02"), "report": report})
}

func (s *Server) wakeRouteWorker() {
	select {
	case s.routeWake <- struct{}{}:
	default:
	}
}

func (s *Server) runRouteWorker(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		journey, found, err := s.store.ClaimNextRoute(ctx)
		if err != nil {
			s.logger.Printf("claim route job: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-s.routeWake:
			case <-time.After(time.Second):
			}
			continue
		}
		if !found {
			// The minute timer picks up routes that `billett requeue-routes`
			// queued from another process, which cannot wake this worker.
			select {
			case <-ctx.Done():
				return
			case <-s.routeWake:
			case <-time.After(routeIdleRecheck):
			}
			continue
		}

		update, matchErr := s.matcher.MatchWithProgress(ctx, journey, func(percent int, message string) {
			if err := s.store.UpdateRouteProgress(ctx, journey.ID, percent, message); err != nil && ctx.Err() == nil {
				s.logger.Printf("save route progress for %s: %v", journey.ID, err)
			}
		})
		if matchErr != nil {
			update = failedRouteUpdate(matchErr)
		}
		if _, err := s.store.UpdateRoute(ctx, journey.ID, update); err != nil && ctx.Err() == nil {
			s.logger.Printf("save route result for %s: %v", journey.ID, err)
		}
	}
}

const routeIdleRecheck = time.Minute

func failedRouteUpdate(routeErr error) model.RouteUpdate {
	return model.RouteUpdate{
		Status:  "error",
		Summary: routeErr.Error(),
	}
}

func (s *Server) serveWeb(writer http.ResponseWriter, request *http.Request) {
	if strings.HasPrefix(request.URL.Path, "/api/") {
		writeError(writer, http.StatusNotFound, fmt.Errorf("not found"))
		return
	}
	// The dashboard is several ES modules that import each other. Embedded
	// files carry no modification time, so a browser would otherwise cache
	// them by heuristic and could mix modules from two versions after an
	// upgrade. They are small; asking every time is cheap.
	writer.Header().Set("Cache-Control", "no-cache")
	s.web.ServeHTTP(writer, request)
}

func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		s.logger.Printf("%s %s", request.Method, request.URL.Path)
		next.ServeHTTP(writer, request)
	})
}

func (s *Server) requireAuthentication(next http.Handler) http.Handler {
	if s.authUsername == "" {
		return next
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		username, password, ok := request.BasicAuth()
		usernameOK := subtle.ConstantTimeCompare([]byte(username), []byte(s.authUsername)) == 1
		passwordOK := subtle.ConstantTimeCompare([]byte(password), []byte(s.authPassword)) == 1
		if !ok || !usernameOK || !passwordOK {
			writer.Header().Set("WWW-Authenticate", `Basic realm="billett", charset="UTF-8"`)
			writeError(writer, http.StatusUnauthorized, fmt.Errorf("authentication required"))
			return
		}
		next.ServeHTTP(writer, request)
	})
}

func (s *Server) requireSameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodGet || request.Method == http.MethodHead || request.Method == http.MethodOptions {
			next.ServeHTTP(writer, request)
			return
		}
		if fetchSite := request.Header.Get("Sec-Fetch-Site"); fetchSite != "" && fetchSite != "same-origin" && fetchSite != "none" {
			writeError(writer, http.StatusForbidden, fmt.Errorf("cross-origin mutation rejected"))
			return
		}
		if origin := request.Header.Get("Origin"); origin != "" {
			parsed, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(parsed.Host, request.Host) {
				writeError(writer, http.StatusForbidden, fmt.Errorf("cross-origin mutation rejected"))
				return
			}
		}
		next.ServeHTTP(writer, request)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("X-Frame-Options", "DENY")
		writer.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		writer.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		writer.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		writer.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' https://unpkg.com; style-src 'self' https://unpkg.com; img-src 'self' data: https://tile.openstreetmap.org; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if strings.HasPrefix(request.URL.Path, "/api/") {
			writer.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(writer, request)
	})
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	if err := json.NewEncoder(writer).Encode(value); err != nil {
		return
	}
}

func writeError(writer http.ResponseWriter, status int, err error) {
	writeJSON(writer, status, map[string]any{"error": err.Error()})
}

func Shutdown(ctx context.Context, server *http.Server) error {
	return server.Shutdown(ctx)
}
