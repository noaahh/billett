package routes

import "testing"

func TestDescribeFailure(t *testing.T) {
	cases := map[string]string{
		"transport API returned 400 Bad Request: " + productionWindowBody:                                                                                          "Timetable for this date is not published",
		"transport API returned 400 Bad Request: " + productionWindowBody + "; current timetable fallback also failed: transport API returned no route candidates": "Timetable for this date is not published, and the current timetable has no matching connection",
		`transport API found no station named "Nowhere Platz"`:                                                                                                     "Station not found in the timetable",
		"transport API returned no connection within the journey's time window (2026-12-03 20:37 to 2026-12-03 22:37)":                                             "No connection found in the journey's time window",
		"transport API returned no route candidates":                                                                                                               "No connection found between these stations",
		`query transport API: Get "https://transport.opendata.ch/v1/connections": context deadline exceeded`:                                                       "Route service unavailable",
		"transport API returned 503 Service Unavailable: upstream down":                                                                                            "Route service unavailable",
		"transport API returned 429 Too Many Requests: slow down":                                                                                                  "Route service rate limit reached; retry later",
		"transport API returned 400 Bad Request: something new":                                                                                                    "Route service rejected the request",
		"parse journey validity start: bad":                                                                                                                        "Journey times are invalid; edit the journey",
		"something nobody has seen":                                                                                                                                "Route could not be reconstructed",
		"":                                                                                                                                                         "",
	}
	for detail, want := range cases {
		if got := DescribeFailure(detail); got != want {
			t.Errorf("DescribeFailure(%q) = %q, want %q", detail, got, want)
		}
	}
}
