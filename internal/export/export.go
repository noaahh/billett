// Package export writes the journey log as JSON, CSV or GeoJSON, for the
// export command and the dashboard's download alike.
package export

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"billett/internal/model"
)

// Formats lists the export formats in the order the dashboard offers them.
var Formats = []string{"json", "csv", "geojson"}

// Supported tells whether format is one of Formats.
func Supported(format string) bool {
	return slices.Contains(Formats, format)
}

// ContentType is the media type a download in format is served with.
func ContentType(format string) string {
	switch format {
	case "csv":
		return "text/csv; charset=utf-8"
	case "geojson":
		return "application/geo+json"
	default:
		return "application/json; charset=utf-8"
	}
}

// Write encodes journeys in format.
func Write(writer io.Writer, format string, journeys []model.Journey) error {
	switch format {
	case "json":
		return json.NewEncoder(writer).Encode(map[string]any{"version": 1, "journeys": journeys})
	case "csv":
		return CSV(writer, journeys)
	case "geojson":
		return GeoJSON(writer, journeys)
	}
	return fmt.Errorf("export format must be json, csv, or geojson")
}

func CSV(writer io.Writer, journeys []model.Journey) error {
	csvWriter := csv.NewWriter(writer)
	if err := csvWriter.Write([]string{"id", "date", "origin", "destination", "valid_from", "valid_to", "evidence_type", "occurrence_status", "time_source", "fare_product", "price_cents", "currency", "route_status", "route_provider", "route_confidence", "notes", "via", "coverage"}); err != nil {
		return err
	}
	for _, journey := range journeys {
		if err := csvWriter.Write([]string{spreadsheetSafe(journey.ID), spreadsheetSafe(journey.JourneyDate), spreadsheetSafe(journey.OriginName),
			spreadsheetSafe(journey.DestinationName), spreadsheetSafe(journey.ValidFrom), spreadsheetSafe(journey.ValidTo), spreadsheetSafe(journey.EvidenceType),
			spreadsheetSafe(journey.OccurrenceStatus), spreadsheetSafe(journey.TimeSource), spreadsheetSafe(journey.FareProduct),
			strconv.FormatInt(journey.PriceCents, 10), journey.Currency, journey.RouteStatus,
			spreadsheetSafe(journey.RouteProvider), strconv.FormatFloat(journey.RouteConfidence, 'f', -1, 64), spreadsheetSafe(journey.Notes),
			spreadsheetSafe(strings.Join(journey.Via, " - ")), journey.Coverage}); err != nil {
			return err
		}
	}
	csvWriter.Flush()
	return csvWriter.Error()
}

func spreadsheetSafe(value string) string {
	trimmed := strings.TrimLeft(value, " \t\r\n")
	if trimmed == "" || !strings.ContainsRune("=+-@", rune(trimmed[0])) {
		return value
	}
	return "'" + value
}

func GeoJSON(writer io.Writer, journeys []model.Journey) error {
	features := make([]map[string]any, 0)
	for _, journey := range journeys {
		if len(journey.RouteGeoJSON) == 0 {
			continue
		}
		var collection struct {
			Features []map[string]any `json:"features"`
		}
		if json.Unmarshal(journey.RouteGeoJSON, &collection) != nil {
			continue
		}
		for _, feature := range collection.Features {
			properties, _ := feature["properties"].(map[string]any)
			if properties == nil {
				properties = make(map[string]any)
			}
			properties["journeyId"] = journey.ID
			properties["date"] = journey.JourneyDate
			properties["origin"] = journey.OriginName
			properties["destination"] = journey.DestinationName
			properties["evidenceType"] = journey.EvidenceType
			properties["occurrenceStatus"] = journey.OccurrenceStatus
			properties["routeProvider"] = journey.RouteProvider
			feature["properties"] = properties
			features = append(features, feature)
		}
	}
	return json.NewEncoder(writer).Encode(map[string]any{"type": "FeatureCollection", "features": features})
}
