package garden

import (
	"testing"
	"time"
)

func TestSchedule(t *testing.T) {
	from := time.Date(2026, 12, 30, 11, 46, 30, 0, time.UTC) // a Wednesday
	for s, want := range map[string]string{
		"* * * * *":        "2026-12-30 11:47",
		"30 2 * * *":       "2026-12-31 02:30",
		"*/20 * * * *":     "2026-12-30 12:00",
		"10-12 11 * * *":   "2026-12-31 11:10",
		"0 9-17/4 * * *":   "2026-12-30 13:00",
		"0 0 * * 0":        "2027-01-03 00:00",
		"0 0 * * 7":        "2027-01-03 00:00",
		"0 0 1,15 * *":     "2027-01-01 00:00",
		"0 0 29 2 *":       "2028-02-29 00:00",
		"0 0 5 * 1":        "2027-01-04 00:00", // Monday comes before the 5th
		"0 0 */10 * 1":     "2027-01-11 00:00", // both must match
		"hourly":           "2026-12-30 12:00",
		"weekly":           "2027-01-04 00:00",
		"59 23 31 12 *":    "2026-12-31 23:59",
		"47 11 30 12 3":    "2026-12-30 11:47",
		"0 5/6 * * 1-5":    "2026-12-30 17:00",
		"0,30 11,12 * * *": "2026-12-30 12:00",
	} {
		p, err := ParseSchedule(s)
		if err != nil {
			t.Errorf("%q: %v", s, err)
			continue
		}
		if got := p.Next(from).Format("2006-01-02 15:04"); got != want {
			t.Errorf("%q: %s, want %s", s, got, want)
		}
	}
	for _, s := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "0 0 30 2 *", "*/0 * * * *", "5-1 * * * *", "a * * * *", "-1 * * * *", "* * * * 8", "1-99 * * * *"} {
		if _, err := ParseSchedule(s); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
	if p, err := ParseSchedule(Manual); p != nil || err != nil {
		t.Error("manual")
	}
}
