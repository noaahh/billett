package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"billett/internal/model"
	"billett/internal/store"
)

// The sample is fictional: invented trips between public stations, invented
// order numbers, and geometry drawn straight through station coordinates
// instead of fetched from the route providers. It covers every state the
// dashboard shows, so screenshots and demos need no real mail and no network.

// sampleStations holds approximate station coordinates as [longitude, latitude].
var sampleStations = map[string][2]float64{
	"Genève":                    {6.1424, 46.2102},
	"Genève-Aéroport":           {6.1094, 46.2318},
	"Genève, Cornavin":          {6.1427, 46.2093},
	"Genève, Plainpalais":       {6.1420, 46.1985},
	"Nyon":                      {6.2393, 46.3833},
	"Morges":                    {6.4947, 46.5103},
	"Renens VD":                 {6.5785, 46.5370},
	"Lausanne":                  {6.6291, 46.5167},
	"Vevey":                     {6.8432, 46.4628},
	"Montreux":                  {6.9101, 46.4353},
	"Aigle":                     {6.9686, 46.3170},
	"Martigny":                  {7.0731, 46.1028},
	"Sion":                      {7.3590, 46.2274},
	"Palézieux":                 {6.8370, 46.5420},
	"Romont FR":                 {6.9180, 46.6960},
	"Fribourg":                  {7.1513, 46.8031},
	"Bern":                      {7.4391, 46.9490},
	"Münsingen":                 {7.5610, 46.8730},
	"Thun":                      {7.6296, 46.7547},
	"Spiez":                     {7.6800, 46.6866},
	"Interlaken West":           {7.8510, 46.6820},
	"Interlaken Ost":            {7.8690, 46.6905},
	"Neuchâtel":                 {6.9358, 46.9967},
	"Biel/Bienne":               {7.2430, 47.1325},
	"Lugano":                    {8.9469, 46.0055},
	"Rivera-Bironico":           {8.9270, 46.1240},
	"Bellinzona":                {9.0294, 46.1955},
	"Chur":                      {9.5290, 46.8530},
	"Landquart":                 {9.5540, 46.9670},
	"Sargans":                   {9.4462, 47.0447},
	"Buchs SG":                  {9.4790, 47.1680},
	"Altstätten SG":             {9.5470, 47.3770},
	"St. Margrethen":            {9.6400, 47.4520},
	"Rorschach":                 {9.4930, 47.4790},
	"St. Gallen":                {9.3700, 47.4232},
	"Lugano, Stazione":          {8.9470, 46.0057},
	"Lugano, Centro":            {8.9510, 46.0045},
	"Lausanne, Ouchy-Olympique": {6.6266, 46.5082},
}

type sampleJourney struct {
	daysAgo    int
	from, to   string
	via        []string
	line       string // mode and line, such as "IR 90"; the mode is its first word
	dep, arr   string // travel times for observed or user-supplied journeys
	valid      string // "all day" or "HH:MM-HH:MM", for tickets timed by validity only
	connection string // the connection the matcher picked, "HH:MM–HH:MM"
	ticket     bool
	occurrence string
	timeSource string
	fare       string
	reduction  string
	priceCents int64
	order      string
	status     string // matched, ambiguous, estimated or error
	failure    string // the stored error of a failed route
}

func sampleJourneys(today time.Time) []sampleJourney {
	journeys := []sampleJourney{
		{daysAgo: 3, from: "Genève, Cornavin", to: "Genève, Plainpalais", line: "T 15", dep: "12:10", arr: "12:18", priceCents: 300, status: "matched"},
		{daysAgo: 4, from: "Bern", to: "Thun", via: []string{"Münsingen"}, line: "IC 61", valid: "all day", connection: "10:04–10:21", ticket: true, occurrence: "unconfirmed", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 900, order: "90418833", status: "matched"},
		{daysAgo: 4, from: "Thun", to: "Bern", via: []string{"Münsingen"}, line: "IC 61", valid: "all day", connection: "17:38–17:56", ticket: true, occurrence: "unconfirmed", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 900, order: "90418833", status: "matched"},
		{daysAgo: 5, from: "Lausanne", to: "Montreux", via: []string{"Vevey"}, line: "IR 90", valid: "16:40-18:10", connection: "16:48–17:09", ticket: true, occurrence: "unconfirmed", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 680, order: "90420117", status: "matched"},
		{daysAgo: 5, from: "Montreux", to: "Lausanne", via: []string{"Vevey"}, line: "IR 90", dep: "18:52", arr: "19:14", priceCents: 680, status: "matched"},
		{daysAgo: 6, from: "Genève", to: "Genève-Aéroport", line: "IR 90", valid: "07:00-08:30", connection: "07:14–07:21", ticket: true, occurrence: "confirmed", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 300, order: "90421502", status: "ambiguous"},
		{daysAgo: 8, from: "Lugano, Stazione", to: "Lugano, Centro", line: "B 2", dep: "12:31", arr: "12:38", priceCents: 230, status: "error",
			failure: `query transport API: Get "https://transport.opendata.ch/v1/connections?from=Lugano%2C+Stazione&to=Lugano%2C+Centro": context deadline exceeded`},
		{daysAgo: 9, from: "Lausanne, Flon (M2)", to: "Lausanne, Ouchy-Olympique", line: "M 2", dep: "13:02", arr: "13:09", priceCents: 230, status: "error",
			failure: `transport API found no station named "Lausanne, Flon (M2)"`},
		{daysAgo: 10, from: "Lausanne", to: "Sion", via: []string{"Vevey", "Montreux", "Aigle", "Martigny"}, line: "IR 90", valid: "all day", connection: "09:20–10:25", ticket: true, occurrence: "excluded", fare: "Sparbillett", reduction: "2. Klasse, Halbtax", priceCents: 1460, order: "90422640", status: "matched"},
		{daysAgo: 11, from: "Neuchâtel", to: "Biel/Bienne", line: "RE", valid: "all day", connection: "11:05–11:20", ticket: true, occurrence: "unconfirmed", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 840, order: "90423011", status: "matched"},
		{daysAgo: 15, from: "Fribourg", to: "Bern", line: "IC 1", valid: "all day", connection: "08:04–08:25", ticket: true, occurrence: "confirmed", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 760, order: "90424480", status: "matched"},
		{daysAgo: 18, from: "Chur", to: "St. Gallen", via: []string{"Landquart", "Sargans", "Buchs SG", "Altstätten SG", "St. Margrethen", "Rorschach"}, line: "RE 13", dep: "09:08", arr: "10:29", ticket: true, occurrence: "confirmed", timeSource: "user_supplied", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 2340, order: "90425093", status: "matched"},
		{daysAgo: 17, from: "St. Gallen", to: "Chur", via: []string{"Rorschach", "St. Margrethen", "Altstätten SG", "Buchs SG", "Sargans", "Landquart"}, line: "RE 13", dep: "17:31", arr: "18:52", ticket: true, occurrence: "confirmed", timeSource: "user_supplied", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 2340, order: "90425093", status: "matched"},
		{daysAgo: 24, from: "Lausanne", to: "Fribourg", via: []string{"Palézieux", "Romont FR"}, line: "IR 15", dep: "08:20", arr: "09:12", ticket: true, occurrence: "confirmed", timeSource: "user_supplied", fare: "Einzelbillett", reduction: "2. Klasse, Halbtax", priceCents: 1380, order: "90426320", status: "matched"},
		{daysAgo: -3, from: "Bern", to: "Interlaken Ost", via: []string{"Münsingen", "Thun", "Spiez", "Interlaken West"}, line: "IC 61", valid: "all day", connection: "09:04–09:56", ticket: true, occurrence: "unconfirmed", fare: "Sparbillett", reduction: "2. Klasse, Halbtax", priceCents: 1320, order: "90427768", status: "matched"},
		{daysAgo: 400, from: "Lugano", to: "Bellinzona", via: []string{"Rivera-Bironico"}, line: "S 10", dep: "16:12", arr: "16:41", priceCents: 700, status: "estimated"},
		{daysAgo: 400, from: "Bellinzona", to: "Lugano", via: []string{"Rivera-Bironico"}, line: "S 10", dep: "08:02", arr: "08:30", priceCents: 700, status: "estimated"},
	}
	// A commute between Lausanne and Genève: weekdays, with Wednesdays at
	// home, then thinning out further back.
	for daysAgo := 0; daysAgo <= 330; daysAgo++ {
		date := today.AddDate(0, 0, -daysAgo)
		weekday := date.Weekday()
		if weekday == time.Saturday || weekday == time.Sunday || weekday == time.Wednesday {
			continue
		}
		if daysAgo > 45 && (weekday != time.Tuesday || (date.YearDay()/7)%2 == 0) {
			continue
		}
		minute := 20 + (daysAgo*7)%20
		journeys = append(journeys, sampleJourney{
			daysAgo: daysAgo, from: "Lausanne", to: "Genève", via: []string{"Renens VD", "Morges", "Nyon"},
			line: "IR 90", dep: fmt.Sprintf("07:%02d", minute), arr: fmt.Sprintf("08:%02d", minute-3),
			priceCents: 1160, status: "matched",
		})
		if daysAgo == 0 {
			continue
		}
		journeys = append(journeys, sampleJourney{
			daysAgo: daysAgo, from: "Genève", to: "Lausanne", via: []string{"Nyon", "Morges", "Renens VD"},
			line: "IR 90", dep: fmt.Sprintf("17:%02d", minute+5), arr: fmt.Sprintf("18:%02d", minute+2),
			priceCents: 1160, status: "matched",
		})
	}
	return journeys
}

func seedSample(databasePath string) error {
	ctx := context.Background()
	location, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		return err
	}
	now := time.Now().In(location)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, location)
	database, err := store.Open(databasePath)
	if err != nil {
		return err
	}
	defer database.Close()

	created := 0
	for index, sample := range sampleJourneys(today) {
		journey, update, err := sample.build(today, index)
		if err != nil {
			return err
		}
		// The last two days arrive as an import, so the status bar has one to
		// show; the rest of the sample predates the import log.
		if sample.daysAgo >= 0 && sample.daysAgo <= 1 {
			ingestion, err := database.BeginIngestion(ctx, model.Ingestion{
				SourceHash: "demo-ingestion-" + journey.SourceHash, SourceKind: "demo",
				SourceName: "demo-sample", EmailSubject: journey.EmailSubject, ParserVersion: "demo",
			})
			if err != nil {
				return err
			}
			if _, err := database.FinishIngestion(ctx, ingestion.ID, "imported", 1, 1, "", false); err != nil {
				return err
			}
			journey.IngestionID = ingestion.ID
		}
		stored, isNew, err := database.InsertJourney(ctx, journey)
		if err != nil {
			return err
		}
		if !isNew {
			continue
		}
		if _, err := database.UpdateRoute(ctx, stored.ID, update); err != nil {
			return err
		}
		created++
	}
	fmt.Printf("seeded %d sample journeys\n", created)
	return nil
}

func (sample sampleJourney) build(today time.Time, index int) (model.Journey, model.RouteUpdate, error) {
	date := today.AddDate(0, 0, -sample.daysAgo)
	clock := func(value string) (time.Time, error) {
		parsed, err := time.ParseInLocation("2006-01-02 15:04", date.Format("2006-01-02")+" "+value, date.Location())
		if err != nil {
			return time.Time{}, fmt.Errorf("sample %d: %w", index, err)
		}
		return parsed, nil
	}
	var validFrom, validTo time.Time
	var err error
	timeSource := sample.timeSource
	switch {
	case sample.valid == "all day":
		validFrom, validTo = date, date.Add(29*time.Hour)
		timeSource = "validity_window"
	case sample.valid != "":
		var startText, endText string
		if _, err := fmt.Sscanf(sample.valid, "%5s-%5s", &startText, &endText); err != nil {
			return model.Journey{}, model.RouteUpdate{}, fmt.Errorf("sample %d validity: %w", index, err)
		}
		if validFrom, err = clock(startText); err != nil {
			return model.Journey{}, model.RouteUpdate{}, err
		}
		if validTo, err = clock(endText); err != nil {
			return model.Journey{}, model.RouteUpdate{}, err
		}
		timeSource = "validity_window"
	default:
		if validFrom, err = clock(sample.dep); err != nil {
			return model.Journey{}, model.RouteUpdate{}, err
		}
		if validTo, err = clock(sample.arr); err != nil {
			return model.Journey{}, model.RouteUpdate{}, err
		}
		if timeSource == "" {
			timeSource = "recorded"
		}
	}

	key := fmt.Sprintf("demo-sample|%s|%s|%s|%s", date.Format("2006-01-02"), sample.from, sample.to, validFrom.Format(time.RFC3339))
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	journey := model.Journey{
		SourceHash:       hash,
		SourceFilename:   "demo-sample",
		MessageID:        fmt.Sprintf("<demo-%s@billett.local>", hash[:16]),
		Sender:           "billett demo seed",
		JourneyDate:      date.Format("2006-01-02"),
		OriginName:       sample.from,
		DestinationName:  sample.to,
		ValidFrom:        validFrom.Format(time.RFC3339),
		ValidTo:          validTo.Format(time.RFC3339),
		TravelClass:      "2. Klasse",
		FareProduct:      "Einzelbillett",
		FareReduction:    "2. Klasse, Halbtax",
		PaymentMethod:    "Demo data",
		PriceCents:       sample.priceCents,
		Currency:         "CHF",
		EvidenceType:     "observed",
		OccurrenceStatus: "confirmed",
		TimeSource:       timeSource,
		OrderNumber:      sample.order,
		RouteStatus:      "pending",
		EmailSubject:     "EasyRide Kaufquittung",
	}
	if sample.ticket {
		journey.EmailSubject = "Ihr Online-Kauf bei der SBB"
		journey.EvidenceType = "ticket"
		journey.OccurrenceStatus = sample.occurrence
		journey.FareProduct = sample.fare
		journey.FareReduction = sample.reduction
		journey.ReferenceNumber = "DEMO-" + hash[:6]
	}

	update := model.RouteUpdate{Status: sample.status}
	if sample.status == "error" {
		update.Summary = sample.failure
		return journey, update, nil
	}
	path := append(append([]string{sample.from}, sample.via...), sample.to)
	coordinates := make([][2]float64, 0, len(path))
	for _, station := range path {
		coordinate, ok := sampleStations[station]
		if !ok {
			return model.Journey{}, model.RouteUpdate{}, fmt.Errorf("sample %d: no coordinates for %s", index, station)
		}
		coordinates = append(coordinates, coordinate)
	}
	mode, line := sample.line, ""
	if _, err := fmt.Sscanf(sample.line, "%s %s", &mode, &line); err != nil {
		mode = sample.line
	}
	geometry, err := json.Marshal(map[string]any{
		"type": "FeatureCollection",
		"features": []any{map[string]any{
			"type":       "Feature",
			"properties": map[string]any{"section": 0, "mode": mode, "line": line, "source": "demo sample"},
			"geometry":   map[string]any{"type": "LineString", "coordinates": coordinates},
		}},
	})
	if err != nil {
		return model.Journey{}, model.RouteUpdate{}, err
	}
	connection := sample.connection
	if connection == "" {
		connection = sample.dep + "–" + sample.arr
	}
	update.GeoJSON = geometry
	update.Provider = "transport.opendata.ch + OpenStreetMap routing"
	update.Confidence = 0.93
	update.Summary = sample.line + " · " + connection
	update.DataVersion = "transport.opendata.ch:" + journey.JourneyDate
	update.TimeEstimated = timeSource == "validity_window"
	switch sample.status {
	case "ambiguous":
		update.Confidence = 0.62
	case "estimated":
		update.Provider = "current timetable topology approximation + " + update.Provider
		update.Confidence = 0.71
		update.Summary = "Approximate historical route using current timetable topology"
		update.DataVersion = "current-timetable:" + today.Format("2006-01-02")
		update.TimeEstimated = true
	}
	return journey, update, nil
}
