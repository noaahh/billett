package routes

import (
	"regexp"
	"strings"
)

var transportStatusPattern = regexp.MustCompile(`transport API returned (\d{3})`)

// DescribeFailure turns the stored error of a failed route into a short
// message for the dashboard. The stored error stays as it is, the raw
// provider answer included; this only names the known cases.
func DescribeFailure(detail string) string {
	if strings.TrimSpace(detail) == "" {
		return ""
	}
	lower := strings.ToLower(detail)
	fallbackFailed := strings.Contains(lower, "current timetable fallback also failed")
	switch {
	case strings.Contains(lower, strings.ToLower(errNoServiceInLoadedTimetable.Error())):
		return "No trip in the loaded timetable, as for a line that runs only in another season, and the stations could not be located to draw it"
	case strings.Contains(lower, strings.ToLower(errNoFixedRoute.Error())):
		return "This ticket has no fixed route"
	case strings.Contains(lower, timetableWindowMarker):
		if fallbackFailed {
			return "Timetable for this date is not published, and the current timetable has no matching connection"
		}
		return "Timetable for this date is not published"
	case strings.Contains(lower, strings.ToLower(errStationNotFound.Error())):
		return "Station not found in the timetable"
	case strings.Contains(lower, strings.ToLower(errNoConnectionInWindow.Error())):
		return "No connection found in the journey's time window"
	case strings.Contains(lower, strings.ToLower(errNoCandidates.Error())):
		return "No connection found between these stations"
	case strings.Contains(lower, "parse journey validity"):
		return "Journey times are invalid; edit the journey"
	case strings.Contains(lower, "query transport api"),
		strings.Contains(lower, "deadline exceeded"),
		strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "no such host"):
		return "Route service unavailable"
	case strings.Contains(lower, "decode transport api response"),
		strings.Contains(lower, "had no usable timestamps"):
		return "Route service sent an unusable answer"
	}
	if matches := transportStatusPattern.FindStringSubmatch(detail); len(matches) == 2 {
		switch status := matches[1]; {
		case status == "429":
			return "Route service rate limit reached; retry later"
		case status[0] == '5':
			return "Route service unavailable"
		default:
			return "Route service rejected the request"
		}
	}
	return "Route could not be reconstructed"
}
