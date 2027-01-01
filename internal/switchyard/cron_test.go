package switchyard

import (
	"testing"
	"time"
)

func utc(y int, m time.Month, d, h, minute int) time.Time {
	return time.Date(y, m, d, h, minute, 0, 0, time.UTC)
}

func mustNext(t *testing.T, expression, zone string, after time.Time) time.Time {
	t.Helper()
	times, err := nextTimes(expression, zone, after, 1)
	if err != nil {
		t.Fatal(err)
	}
	return times[0]
}

func TestCronWeekdays(t *testing.T) {
	times, err := nextTimes("0 9 * * 1-5", "UTC", utc(2026, 12, 4, 10, 0), 5)
	if err != nil {
		t.Fatal(err)
	}
	for index, at := range times {
		if at.Weekday() != time.Weekday(index+1) || at.Hour() != 9 {
			t.Fatalf("time %d is %v", index, at)
		}
	}
}

func TestCronFields(t *testing.T) {
	start := utc(2026, 12, 4, 10, 2)
	if a, b := mustNext(t, "0 0 * * 0", "UTC", start), mustNext(t, "0 0 * * 7", "UTC", start); !a.Equal(b) || a.Weekday() != time.Sunday {
		t.Fatalf("sunday: %v and %v", a, b)
	}
	if at := mustNext(t, "*/5 * * * *", "UTC", start); at.Minute() != 5 {
		t.Fatal(at)
	}
	if at := mustNext(t, "7/20 * * * *", "UTC", start); at.Minute() != 7 {
		t.Fatal(at)
	}
	if at := mustNext(t, "0 0 * JAN,mar mon", "UTC", start); !at.Equal(utc(2027, 1, 4, 0, 0)) {
		t.Fatal(at)
	}
	if at := mustNext(t, "0 0 13 * 5", "UTC", start); !at.Equal(utc(2026, 12, 11, 0, 0)) {
		t.Fatalf("day or weekday: %v", at)
	}
	if at := mustNext(t, "0 0 29 2 *", "UTC", start); !at.Equal(utc(2028, 2, 29, 0, 0)) {
		t.Fatalf("leap day: %v", at)
	}
}

func TestCronZones(t *testing.T) {
	zone, _ := time.LoadLocation("America/New_York")
	if at := mustNext(t, "0 9 * * *", "America/New_York", utc(2026, 12, 4, 0, 0)); at.In(zone).Hour() != 9 {
		t.Fatal(at)
	}
	if at := mustNext(t, "30 2 * * *", "America/New_York", utc(2027, 3, 14, 5, 0)); !at.Equal(utc(2027, 3, 15, 6, 30)) {
		t.Fatalf("missing hour: %v", at)
	}
	if at := mustNext(t, "0 9 * * *", "Asia/Kolkata", utc(2026, 12, 4, 0, 0)); !at.Equal(utc(2026, 12, 4, 3, 30)) {
		t.Fatal(at)
	}
}

func TestCronRefuses(t *testing.T) {
	for _, expression := range []string{"not a cron", "* * * *", "60 * * * *", "* * 0 * *", "*/0 * * * *", "5-1 * * * *", "0 0 31 2 *", "a * * * *", "1- * * * *"} {
		if _, err := nextTimes(expression, "UTC", utc(2026, 1, 1, 0, 0), 1); err == nil {
			t.Errorf("%q was accepted", expression)
		}
	}
	for _, zone := range []string{"Mars/Base", "Local", "../etc/passwd"} {
		if _, err := nextTimes("* * * * *", zone, utc(2026, 1, 1, 0, 0), 1); err == nil {
			t.Errorf("zone %q was accepted", zone)
		}
	}
}
