package switchyard

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

const cronHorizonYears = 5

type cronSpec struct {
	minutes, hours, days, months, weekdays []bool
	dayRestricted, weekdayRestricted       bool
}

var (
	monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	dayNames   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

func parseCron(expression string) (*cronSpec, error) {
	fields := strings.Fields(expression)
	if len(fields) != 5 {
		return nil, fmt.Errorf("a cron expression needs five fields")
	}
	var spec cronSpec
	var err error
	if spec.minutes, err = cronField(fields[0], 0, 59, nil); err != nil {
		return nil, err
	}
	if spec.hours, err = cronField(fields[1], 0, 23, nil); err != nil {
		return nil, err
	}
	if spec.days, err = cronField(fields[2], 1, 31, nil); err != nil {
		return nil, err
	}
	if spec.months, err = cronField(fields[3], 1, 12, monthNames); err != nil {
		return nil, err
	}
	if spec.weekdays, err = cronField(fields[4], 0, 7, dayNames); err != nil {
		return nil, err
	}
	spec.weekdays[0] = spec.weekdays[0] || spec.weekdays[7]
	spec.dayRestricted = fields[2] != "*"
	spec.weekdayRestricted = fields[4] != "*"
	return &spec, nil
}

func cronField(field string, low, high int, names []string) ([]bool, error) {
	set := make([]bool, high-low+1)
	for _, part := range strings.Split(field, ",") {
		span, stepText, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			parsed, err := strconv.ParseUint(stepText, 10, 16)
			if err != nil {
				return nil, fmt.Errorf("bad step in %q", field)
			}
			if parsed == 0 {
				return nil, fmt.Errorf("step of zero in %q", field)
			}
			step = int(parsed)
		}
		from, to := low, high
		if span != "*" {
			var err error
			first, last, ranged := strings.Cut(span, "-")
			if from, err = cronValue(first, low, high, names); err != nil {
				return nil, err
			}
			switch {
			case ranged:
				if to, err = cronValue(last, low, high, names); err != nil {
					return nil, err
				}
			case !stepped:
				to = from
			}
		}
		if from > to {
			return nil, fmt.Errorf("range %q is reversed", span)
		}
		for value := from; value <= to; value += step {
			set[value-low] = true
		}
	}
	return set, nil
}

func cronValue(token string, low, high int, names []string) (int, error) {
	token = strings.TrimSpace(token)
	if number, err := strconv.ParseUint(token, 10, 32); err == nil {
		if int(number) < low || int(number) > high {
			return 0, fmt.Errorf("value %d is out of range", number)
		}
		return int(number), nil
	}
	for index, name := range names {
		if strings.EqualFold(token, name) {
			return low + index, nil
		}
	}
	return 0, fmt.Errorf("%q is not a valid cron value", token)
}

func (c *cronSpec) dayMatches(local time.Time) bool {
	if !c.months[int(local.Month())-1] {
		return false
	}
	day, weekday := c.days[local.Day()-1], c.weekdays[int(local.Weekday())]
	switch {
	case c.dayRestricted && c.weekdayRestricted:
		return day || weekday
	case c.dayRestricted:
		return day
	case c.weekdayRestricted:
		return weekday
	default:
		return true
	}
}

func (c *cronSpec) next(after time.Time, zone *time.Location) (time.Time, bool) {
	candidate := after.UTC().Truncate(time.Minute).Add(time.Minute)
	limit := candidate.AddDate(cronHorizonYears, 0, 0)
	for candidate.Before(limit) {
		local := candidate.In(zone)
		if !c.dayMatches(local) {
			following := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, zone).UTC()
			if !following.After(candidate) {
				following = candidate.Add(time.Hour)
			}
			candidate = following
			continue
		}
		if !c.hours[local.Hour()] {
			candidate = candidate.Add(time.Duration(60-local.Minute()) * time.Minute)
			continue
		}
		if c.minutes[local.Minute()] {
			return candidate, true
		}
		candidate = candidate.Add(time.Minute)
	}
	return time.Time{}, false
}

func loadZone(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "UTC"
	}
	if name == "Local" {
		return nil, fmt.Errorf("the time zone %q is not known", name)
	}
	zone, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("the time zone %q is not known", name)
	}
	return zone, nil
}

func nextTimes(expression, zoneName string, after time.Time, count int) ([]time.Time, error) {
	spec, err := parseCron(expression)
	if err != nil {
		return nil, err
	}
	zone, err := loadZone(zoneName)
	if err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, count)
	for range count {
		next, ok := spec.next(after, zone)
		if !ok {
			if len(out) == 0 {
				return nil, fmt.Errorf("this schedule has no date in the next %d years", cronHorizonYears)
			}
			break
		}
		out = append(out, next)
		after = next
	}
	return out, nil
}
