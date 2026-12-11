package export

import (
	"encoding/csv"
	"strings"
	"testing"

	"billett/internal/model"
)

func TestCSVExportNeutralizesSpreadsheetFormulas(t *testing.T) {
	var output strings.Builder
	if err := CSV(&output, []model.Journey{{
		ID: "id", JourneyDate: "2026-08-08", OriginName: "=IMPORTXML(\"https://example.test\")", Notes: "@SUM(1,1)",
	}}); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(output.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if rows[1][2] != "'=IMPORTXML(\"https://example.test\")" || rows[1][15] != "'@SUM(1,1)" {
		t.Fatalf("formula cells were not neutralized: %q %q", rows[1][2], rows[1][15])
	}
}
