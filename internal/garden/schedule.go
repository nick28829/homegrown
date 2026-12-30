package garden

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Manual is the schedule of a task that only runs when someone starts it.
const Manual = "manual"

// Schedule says when a task runs, in the format of cron: minute, hour, day of
// the month, month and day of the week, all in UTC.
type Schedule struct {
	minute, hour, day, month, weekday uint64 // sets of bits
	anyDay, anyWeekday                bool
}

var errSchedule = errors.New(`a schedule has five parts: minute, hour, day, month and day of the week, for example "30 2 * * *" for 02:30 UTC every day. Or use hourly, daily, weekly or manual`)

// ParseSchedule reads a schedule. It is nil for tasks that are only started by
// hand.
func ParseSchedule(s string) (*Schedule, error) {
	switch s {
	case Manual:
		return nil, nil
	case "hourly":
		s = "0 * * * *"
	case "daily":
		s = "0 0 * * *"
	case "weekly":
		s = "0 0 * * 1"
	}
	f := strings.Fields(s)
	if len(f) != 5 {
		return nil, errSchedule
	}
	var p Schedule
	for i, part := range []struct {
		to       *uint64
		min, max int
	}{{&p.minute, 0, 59}, {&p.hour, 0, 23}, {&p.day, 1, 31}, {&p.month, 1, 12}, {&p.weekday, 0, 7}} {
		var err error
		if *part.to, err = parseSet(f[i], part.min, part.max); err != nil {
			return nil, err
		}
	}
	if p.weekday&(1<<7) != 0 {
		p.weekday |= 1 // both 0 and 7 are Sunday
	}
	p.anyDay, p.anyWeekday = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	if p.Next(time.Now()).IsZero() {
		return nil, errors.New("this schedule never comes, for example because the month has no such day")
	}
	return &p, nil
}

func parseSet(s string, low, high int) (uint64, error) {
	var set uint64
	for item := range strings.SplitSeq(s, ",") {
		span, every, stepped := strings.Cut(item, "/")
		step := 1
		var err error
		if stepped {
			if step, err = strconv.Atoi(every); err != nil || step < 1 {
				return 0, fmt.Errorf("%q in the schedule: the step must be a number above 0", item)
			}
		}
		from, to := low, high
		if span != "*" {
			a, b, isRange := strings.Cut(span, "-")
			if from, err = strconv.Atoi(a); err != nil {
				return 0, errSchedule
			}
			if isRange {
				if to, err = strconv.Atoi(b); err != nil {
					return 0, errSchedule
				}
			} else if !stepped {
				to = from
			}
		}
		if from < low || to > high || from > to {
			return 0, fmt.Errorf("%q in the schedule must be within %d and %d", item, low, high)
		}
		for i := from; i <= to; i += step {
			set |= 1 << i
		}
	}
	return set, nil
}

func has(set uint64, i int) bool { return set&(1<<i) != 0 }

// Next returns the first moment after t, or zero if there is none within some
// years.
func (p *Schedule) Next(t time.Time) time.Time {
	t = t.UTC().Truncate(time.Minute).Add(time.Minute)
	for end := t.AddDate(9, 0, 0); t.Before(end); {
		if !has(p.month, int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		// As in cron, one of the two is enough if both are limited.
		day, weekday := has(p.day, t.Day()), has(p.weekday, int(t.Weekday()))
		ok := day && weekday
		if !p.anyDay && !p.anyWeekday {
			ok = day || weekday
		}
		switch {
		case !ok:
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC)
		case !has(p.hour, t.Hour()):
			t = t.Truncate(time.Hour).Add(time.Hour)
		case !has(p.minute, t.Minute()):
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}

// Run is one execution of a task.
type Run struct {
	ID      string // of its container
	Started time.Time
	Ended   time.Time `json:",omitzero"`
	OK      bool
	Message string `json:",omitempty"` // why it failed
}

// MaxRuns of a task are remembered.
const MaxRuns = 10
