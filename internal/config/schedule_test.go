package config

import (
	"strings"
	"testing"
	"time"
)

func TestScheduleNext(t *testing.T) { // M20, D246
	at := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	tests := []struct {
		spec, from, want string
	}{
		{"0 3 * * *", "2026-12-05 12:00", "2026-12-06 03:00"},
		{"0 3 * * *", "2026-12-05 02:59", "2026-12-05 03:00"},
		{"0 3 * * *", "2026-12-05 03:00", "2026-12-06 03:00"}, // strictly after
		{"*/15 * * * *", "2026-12-05 12:07", "2026-12-05 12:15"},
		{"0 6 * * 1", "2026-12-05 12:00", "2026-12-07 06:00"}, // 2026-12-05 is a Saturday
		{"30 2 1 * *", "2026-12-05 12:00", "2027-01-01 02:30"},
		{"0 0 * * 0", "2026-12-05 12:00", "2026-12-06 00:00"},
		{"0 0 * * 7", "2026-12-05 12:00", "2026-12-06 00:00"}, // 7 is Sunday
		{"0 9-17/4 * * 1-5", "2026-12-05 12:00", "2026-12-07 09:00"},
		{"0,30 * * * *", "2026-12-05 12:10", "2026-12-05 12:30"},
		{"0 0 29 2 *", "2026-12-05 12:00", "2028-02-29 00:00"},
		{"5/20 * * * *", "2026-12-05 12:30", "2026-12-05 12:45"},
		// Both day fields restricted: either matches.
		{"0 0 13 * 5", "2026-12-05 12:00", "2026-12-11 00:00"},
		{"  0   3 * * *  ", "2026-12-05 12:00", "2026-12-06 03:00"},
	}
	for _, tc := range tests {
		s, err := ParseSchedule(tc.spec)
		if err != nil {
			t.Errorf("ParseSchedule(%q): %v", tc.spec, err)
			continue
		}
		if got := s.Next(at(tc.from)); !got.Equal(at(tc.want)) {
			t.Errorf("%q after %s = %s, want %s", tc.spec, tc.from, got.Format("2006-01-02 15:04"), tc.want)
		}
	}
}

func TestScheduleNextUTC(t *testing.T) { // M20, D246: the schedule is in UTC whatever zone t carries
	s, err := ParseSchedule("0 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("x", 5*3600)
	got := s.Next(time.Date(2026, 12, 5, 12, 0, 0, 0, zone)) // 07:00 UTC
	if want := time.Date(2026, 12, 6, 3, 0, 0, 0, time.UTC); !got.Equal(want) || got.Location() != time.UTC {
		t.Errorf("Next = %v, want %v", got, want)
	}
}

func TestParseScheduleRejects(t *testing.T) { // M20, D246
	for spec, want := range map[string]string{
		"":              "5 fields",
		"* * * *":       "5 fields",
		"* * * * * *":   "5 fields",
		"@daily":        "5 fields",
		"60 * * * *":    "minute",
		"* 24 * * *":    "hour",
		"* * 0 * *":     "day of month",
		"* * * 13 *":    "month",
		"* * * * 8":     "day of week",
		"*/0 * * * *":   "step",
		"a * * * *":     "not a number",
		"5-1 * * * *":   "outside",
		"1,,2 * * * *":  "empty",
		"1-x * * * *":   "range",
		"* * * mon *":   "month",
		"0 0 31 2 *":    "never fires",
		"0 0 30 2 *":    "never fires",
		"*/100 * * * *": "step",
	} {
		_, err := ParseSchedule(spec)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseSchedule(%q) = %v, want an error naming %q", spec, err, want)
		}
	}
}

func TestScheduleString(t *testing.T) { // M20, D246
	s, err := ParseSchedule(" 0  6 * *  1 ")
	if err != nil || s.String() != "0 6 * * 1" {
		t.Fatalf("String = %q, %v", s.String(), err)
	}
}
