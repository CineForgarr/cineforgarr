// Package notifications defines local reporting windows. It contains no
// delivery transport and does not read or change media.
package notifications

import "time"

type Period struct {
	Name       string
	Start, End time.Time
}

// ClosedPeriods returns the most recent complete UTC day, Monday-based week
// and calendar month. Reporting intentionally does not replay an entire
// historical backlog after downtime.
func ClosedPeriods(at time.Time) []Period {
	utc := at.UTC()
	day := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	weekday := (int(day.Weekday()) + 6) % 7 // Monday = 0.
	week := day.AddDate(0, 0, -weekday)
	month := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	return []Period{
		{Name: "daily", Start: day.AddDate(0, 0, -1), End: day},
		{Name: "weekly", Start: week.AddDate(0, 0, -7), End: week},
		{Name: "monthly", Start: month.AddDate(0, -1, 0), End: month},
	}
}
