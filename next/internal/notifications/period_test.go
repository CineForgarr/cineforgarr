package notifications

import (
	"reflect"
	"testing"
	"time"
)

func TestClosedCalendarPeriodsUseUTCAndExcludeInProgressPeriods(t *testing.T) {
	at := time.Date(2024, 3, 3, 22, 30, 0, 0, time.FixedZone("Fixture", -6*60*60))
	var got [][3]string
	for _, p := range ClosedPeriods(at) {
		got = append(got, [3]string{p.Name, p.Start.Format(time.DateOnly), p.End.Format(time.DateOnly)})
	}
	want := [][3]string{
		{"daily", "2024-03-03", "2024-03-04"},
		{"weekly", "2024-02-26", "2024-03-04"},
		{"monthly", "2024-02-01", "2024-03-01"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v vs %v", got, want)
	}
}
