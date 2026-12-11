package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"billett/internal/model"
	"billett/internal/store"
)

func TestBackupRestoreAndExportCommands(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "billett.sqlite")
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	_, created, err := database.InsertJourney(context.Background(), model.Journey{
		SourceHash:      "command-test",
		EmailSubject:    "EasyRide Kaufquittung",
		JourneyDate:     "2026-08-08",
		OriginName:      "Zürich",
		DestinationName: "Bern",
		ValidFrom:       "2026-08-08T10:00:00+02:00",
		ValidTo:         "2026-08-08T11:00:00+02:00",
		PriceCents:      1200,
		Currency:        "CHF",
		RouteStatus:     "pending",
	})
	if err != nil || !created {
		t.Fatalf("seed command test: created=%v err=%v", created, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	backupPath := filepath.Join(directory, "backup.sqlite")
	if err := backupDatabase([]string{"-db", databasePath, "--output", backupPath}); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyDatabase(backupPath); err != nil {
		t.Fatal(err)
	}

	jsonPath := filepath.Join(directory, "journeys.json")
	if err := exportJourneys([]string{"-db", databasePath, "--format", "json", "--output", jsonPath}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	var exported struct {
		Version  int             `json:"version"`
		Journeys []model.Journey `json:"journeys"`
	}
	if err := json.Unmarshal(raw, &exported); err != nil {
		t.Fatal(err)
	}
	if exported.Version != 1 || len(exported.Journeys) != 1 {
		t.Fatalf("unexpected export: version=%d journeys=%d", exported.Version, len(exported.Journeys))
	}

	restoredPath := filepath.Join(directory, "restored.sqlite")
	if err := restoreDatabase([]string{"-db", restoredPath, "--from", backupPath}); err != nil {
		t.Fatal(err)
	}
	if err := verifyDatabase([]string{restoredPath}); err != nil {
		t.Fatal(err)
	}
}

func TestListenSecurityRequiresCompleteCredentialsOutsideLoopback(t *testing.T) {
	if err := validateListenSecurity("127.0.0.1:8080", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := validateListenSecurity("0.0.0.0:8080", "", ""); err == nil {
		t.Fatal("non-loopback listener accepted without authentication")
	}
	if err := validateListenSecurity("0.0.0.0:8080", "owner", ""); err == nil {
		t.Fatal("partial authentication configuration was accepted")
	}
	if err := validateListenSecurity("0.0.0.0:8080", "owner", "password"); err != nil {
		t.Fatal(err)
	}
}

func TestRequeueRoutesCommand(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "billett.sqlite")
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	journey, _, err := database.InsertJourney(context.Background(), model.Journey{
		SourceHash: "requeue-command", EmailSubject: "EasyRide Kaufquittung",
		JourneyDate: "2026-11-29", OriginName: "Sierre, Bahnhof", DestinationName: "Leuk",
		ValidFrom: "2026-11-29T10:08:00+01:00", ValidTo: "2026-11-29T10:58:00+01:00",
		Currency: "CHF", RouteStatus: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateRoute(context.Background(), journey.ID, model.RouteUpdate{Status: "error", Summary: "transport API returned no route candidates"}); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	if err := requeueRoutes([]string{"-db", databasePath}); err != nil {
		t.Fatal(err)
	}
	database, err = store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	stored, err := database.GetJourney(context.Background(), journey.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.RouteStatus != "queued" {
		t.Fatalf("route status: got %q, want queued", stored.RouteStatus)
	}
}

func TestSeedSampleCoversEveryDashboardState(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "demo.sqlite")
	if err := seedDemo([]string{"-db", databasePath, "-sample"}); err != nil {
		t.Fatal(err)
	}
	// A second run finds the same journeys and adds nothing.
	if err := seedDemo([]string{"-db", databasePath, "-sample"}); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	journeys, err := database.ListJourneys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(journeys) < 40 {
		t.Fatalf("sample size: %d", len(journeys))
	}
	seen := map[string]bool{}
	for _, journey := range journeys {
		seen[journey.RouteStatus] = true
		seen[journey.OccurrenceStatus] = true
		seen[journey.TimeSource] = true
		seen[journey.EvidenceType] = true
		if journey.RouteStatus == "error" && journey.RouteFailure == "" {
			t.Errorf("failed sample route without a reason: %+v", journey)
		}
		if journey.RouteStatus != "error" && len(journey.RouteGeoJSON) == 0 {
			t.Errorf("sample route without geometry: %s to %s", journey.OriginName, journey.DestinationName)
		}
	}
	for _, state := range []string{"matched", "ambiguous", "estimated", "error", "confirmed", "unconfirmed", "excluded", "recorded", "validity_window", "user_supplied", "observed", "ticket"} {
		if !seen[state] {
			t.Errorf("the sample has no %s journey", state)
		}
	}
}
