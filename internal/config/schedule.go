package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed five-field cron expression in UTC (M20, D246): minute,
// hour, day of month, month and day of week. A field is `*`, a number, a range
// `a-b`, a step `*/n` or `a-b/n`, or a comma list of those; day of week runs
// 0 to 7 with 0 and 7 both Sunday. When both day fields are restricted a time
// matches either, as in Vixie cron. Names (mon, jan) and macros (@daily) are
// not accepted. The scheduler (D250) and save-time validation share this
// parser so what validates is what fires.
type Schedule struct {
	spec                          string
	minute, hour, dom, month, dow uint64
	domRestricted, dowRestricted  bool
}

// scheduleHorizon bounds how far Next looks: a leap day is four years off.
const scheduleHorizon = 5 * 366 * 24 * time.Hour

type scheduleField struct {
	name     string
	min, max int
}

var scheduleFields = [5]scheduleField{
	{"minute", 0, 59}, {"hour", 0, 23}, {"day of month", 1, 31}, {"month", 1, 12}, {"day of week", 0, 7},
}

// ParseSchedule parses a five-field cron expression. It rejects an expression
// that never fires, such as "0 0 31 2 *".
func ParseSchedule(spec string) (Schedule, error) {
	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return Schedule{}, fmt.Errorf("schedule %q: want 5 fields (minute hour day-of-month month day-of-week), got %d", spec, len(fields))
	}
	var masks [5]uint64
	for i, f := range fields {
		m, err := parseScheduleField(f, scheduleFields[i])
		if err != nil {
			return Schedule{}, fmt.Errorf("schedule %q: %s: %w", spec, scheduleFields[i].name, err)
		}
		masks[i] = m
	}
	// 7 is Sunday too.
	if masks[4]&(1<<7) != 0 {
		masks[4] = masks[4]&^(1<<7) | 1
	}
	s := Schedule{spec: strings.Join(fields, " "), minute: masks[0], hour: masks[1], dom: masks[2], month: masks[3], dow: masks[4],
		domRestricted: fields[2][0] != '*', dowRestricted: fields[4][0] != '*'}
	if s.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)).IsZero() {
		return Schedule{}, fmt.Errorf("schedule %q: never fires", spec)
	}
	return s, nil
}

func parseScheduleField(f string, spec scheduleField) (uint64, error) {
	var mask uint64
	for part := range strings.SplitSeq(f, ",") {
		if part == "" {
			return 0, errors.New("empty list element")
		}
		rng, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 || n > spec.max {
				return 0, fmt.Errorf("step %q must be a number from 1 to %d", stepText, spec.max)
			}
			step = n
		}
		lo, hi := spec.min, spec.max
		switch {
		case rng == "*":
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err1, err2 error
			lo, err1 = strconv.Atoi(a)
			hi, err2 = strconv.Atoi(b)
			if err1 != nil || err2 != nil {
				return 0, fmt.Errorf("range %q is not two numbers", rng)
			}
		default:
			n, err := strconv.Atoi(rng)
			if err != nil {
				return 0, fmt.Errorf("%q is not a number", rng)
			}
			lo = n
			if !hasStep { // "5/10" runs from 5 to the end, as most crons read it
				hi = n
			}
		}
		if lo < spec.min || hi > spec.max || lo > hi {
			return 0, fmt.Errorf("%q is outside %d-%d", part, spec.min, spec.max)
		}
		for v := lo; v <= hi; v += step {
			mask |= 1 << uint(v)
		}
	}
	return mask, nil
}

// String is the expression, fields separated by single spaces.
func (s Schedule) String() string { return s.spec }

// Next returns the first time after t, in UTC, that the schedule fires, on a
// whole minute; the zero time when it does not fire within five years.
func (s Schedule) Next(t time.Time) time.Time {
	t = t.UTC().Truncate(time.Minute).Add(time.Minute)
	limit := t.Add(scheduleHorizon)
	for t.Before(limit) {
		switch {
		case s.month&(1<<uint(t.Month())) == 0:
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		case !s.dayMatches(t):
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC)
		case s.hour&(1<<uint(t.Hour())) == 0:
			t = t.Truncate(time.Hour).Add(time.Hour)
		case s.minute&(1<<uint(t.Minute())) == 0:
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}

func (s Schedule) dayMatches(t time.Time) bool {
	dom := s.dom&(1<<uint(t.Day())) != 0
	dow := s.dow&(1<<uint(t.Weekday())) != 0
	switch {
	case s.domRestricted && s.dowRestricted:
		return dom || dow
	case s.domRestricted:
		return dom
	case s.dowRestricted:
		return dow
	}
	return true
}
