package recur

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/caltime"
)

const (
	mo = iota
	tu
	we
	th
	fr
	sa
	su
)

func local(t testing.TB, s string) caltime.Local {
	t.Helper()

	if len(s) == len("2006-01-02") {
		s += "T09:00:00"
	}

	l, err := caltime.ParseLocal(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}

	return l
}

func until(t testing.TB, s string) *caltime.Local {
	l := local(t, s)

	return &l
}

// expand returns the first n occurrences, dates at 9:00 without their time.
func expand(t testing.TB, r Rule, start caltime.Local, n int) []string {
	t.Helper()

	i, err := New(r, start)
	if err != nil {
		t.Fatal(err)
	}

	var out []string

	for len(out) < n {
		l, ok := i.Next()
		if !ok {
			break
		}

		out = append(out, strings.TrimSuffix(l.String(), "T09:00:00"))
	}

	if i.Err() != nil {
		t.Fatal(i.Err())
	}

	return out
}

// TestExamples: the examples of RFC 5545, section 3.8.5.3, with the dates that
// it lists. All start at 9:00.
func TestExamples(t *testing.T) {
	day := func(d int) []NDay { return []NDay{{Day: d}} }

	for _, tc := range []struct {
		name, start, want string
		rule              Rule
	}{
		{"every other week, Sunday first", "1997-09-02", "1997-09-02 1997-09-16 1997-09-30 1997-10-14 1997-10-28", Rule{Frequency: Weekly, Interval: 2, FirstDayOfWeek: su}},
		{"Tuesday and Thursday, count", "1997-09-02", "1997-09-02 1997-09-04 1997-09-09 1997-09-11 1997-09-16 1997-09-18 1997-09-23 1997-09-25 1997-09-30 1997-10-02", Rule{Frequency: Weekly, Count: 10, FirstDayOfWeek: su, ByDay: []NDay{{Day: tu}, {Day: th}}}},
		{"first Friday, until", "1997-09-05", "1997-09-05 1997-10-03 1997-11-07 1997-12-05", Rule{Frequency: Monthly, Until: until(t, "1997-12-24T00:00:00"), ByDay: []NDay{{fr, 1}}}},
		{"first and last Sunday, every other month", "1997-09-07", "1997-09-07 1997-09-28 1997-11-02 1997-11-30 1998-01-04 1998-01-25 1998-03-01 1998-03-29 1998-05-03 1998-05-31", Rule{Frequency: Monthly, Interval: 2, Count: 10, ByDay: []NDay{{su, 1}, {su, -1}}}},
		{"second to last Monday", "1997-09-22", "1997-09-22 1997-10-20 1997-11-17 1997-12-22 1998-01-19 1998-02-16", Rule{Frequency: Monthly, Count: 6, ByDay: []NDay{{mo, -2}}}},
		{"third to last day of the month", "1997-09-28", "1997-09-28 1997-10-29 1997-11-28 1997-12-29 1998-01-29 1998-02-26", Rule{Frequency: Monthly, ByMonthDay: []int{-3}}},
		{"first and last day of the month", "1997-09-30", "1997-09-30 1997-10-01 1997-10-31 1997-11-01 1997-11-30 1997-12-01 1997-12-31 1998-01-01 1998-01-31 1998-02-01", Rule{Frequency: Monthly, Count: 10, ByMonthDay: []int{1, -1}}},
		{"June and July", "1997-06-10", "1997-06-10 1997-07-10 1998-06-10 1998-07-10", Rule{Frequency: Yearly, Count: 4, ByMonth: []int{6, 7}}},
		{"days of the year, every third year", "1997-01-01", "1997-01-01 1997-04-10 1997-07-19 2000-01-01 2000-04-09 2000-07-18 2003-01-01 2003-04-10 2003-07-19 2006-01-01", Rule{Frequency: Yearly, Interval: 3, Count: 10, ByYearDay: []int{1, 100, 200}}},
		{"20th Monday of the year", "1997-05-19", "1997-05-19 1998-05-18 1999-05-17", Rule{Frequency: Yearly, ByDay: []NDay{{mo, 20}}}},
		{"Monday of week 20", "1997-05-12", "1997-05-12 1998-05-11 1999-05-17", Rule{Frequency: Yearly, ByWeekNo: []int{20}, ByDay: day(mo)}},
		{"Thursdays in March", "1997-03-13", "1997-03-13 1997-03-20 1997-03-27 1998-03-05 1998-03-12", Rule{Frequency: Yearly, ByMonth: []int{3}, ByDay: day(th)}},
		// The start is an occurrence here, as JSCalendar has it; the RFC excludes it by hand.
		{"Friday the 13th", "1997-09-02", "1997-09-02 1998-02-13 1998-03-13 1998-11-13 1999-08-13 2000-10-13", Rule{Frequency: Monthly, ByDay: day(fr), ByMonthDay: []int{13}}},
		{"US election day", "1996-11-05", "1996-11-05 2000-11-07 2004-11-02", Rule{Frequency: Yearly, Interval: 4, ByMonth: []int{11}, ByDay: day(tu), ByMonthDay: []int{2, 3, 4, 5, 6, 7, 8}}},
		{"third of Tuesday to Thursday", "1997-09-04", "1997-09-04 1997-10-07 1997-11-06", Rule{Frequency: Monthly, Count: 3, ByDay: []NDay{{Day: tu}, {Day: we}, {Day: th}}, BySetPosition: []int{3}}},
		{"second to last weekday", "1997-09-29", "1997-09-29 1997-10-30 1997-11-27 1997-12-30 1998-01-29", Rule{Frequency: Monthly, ByDay: []NDay{{Day: mo}, {Day: tu}, {Day: we}, {Day: th}, {Day: fr}}, BySetPosition: []int{-2}}},
		{"every 3 hours", "1997-09-02", "1997-09-02 1997-09-02T12:00:00 1997-09-02T15:00:00", Rule{Frequency: Hourly, Interval: 3, Until: until(t, "1997-09-02T17:00:00")}},
		{"every hour and a half", "1997-09-02", "1997-09-02 1997-09-02T10:30:00 1997-09-02T12:00:00 1997-09-02T13:30:00", Rule{Frequency: Minutely, Interval: 90, Count: 4}},
		{"weeks from Monday", "1997-08-05", "1997-08-05 1997-08-10 1997-08-19 1997-08-24", Rule{Frequency: Weekly, Interval: 2, Count: 4, ByDay: []NDay{{Day: tu}, {Day: su}}}},
		{"weeks from Sunday", "1997-08-05", "1997-08-05 1997-08-17 1997-08-19 1997-08-31", Rule{Frequency: Weekly, Interval: 2, Count: 4, FirstDayOfWeek: su, ByDay: []NDay{{Day: tu}, {Day: su}}}},
		{"invalid dates left out", "2007-01-15", "2007-01-15 2007-01-30 2007-02-15 2007-03-15 2007-03-30", Rule{Frequency: Monthly, Count: 5, ByMonthDay: []int{15, 30}}},
	} {
		if got := strings.Join(expand(t, tc.rule, local(t, tc.start), strings.Count(tc.want, " ")+1), " "); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

// TestSkip: the 31st of each month and 29 February, as in RFC 7529, section 6.
func TestSkip(t *testing.T) {
	for _, tc := range []struct {
		start, want string
		rule        Rule
	}{
		{"2014-01-31", "2014-01-31 2014-02-28 2014-03-31 2014-04-30", Rule{Frequency: Monthly, Skip: Backward, Count: 4}},
		{"2014-01-31", "2014-01-31 2014-03-01 2014-03-31 2014-05-01", Rule{Frequency: Monthly, Skip: Forward, Count: 4}},
		{"2014-01-31", "2014-01-31 2014-03-31 2014-05-31", Rule{Frequency: Monthly, Count: 3}},
		{"2016-02-29", "2016-02-29 2017-02-28 2018-02-28 2019-02-28 2020-02-29", Rule{Frequency: Yearly, Skip: Backward, Count: 5}},
		{"2016-02-29", "2016-02-29 2017-03-01 2018-03-01 2019-03-01 2020-02-29", Rule{Frequency: Yearly, Skip: Forward, Count: 5}},
		// February's 30th and 31st become one day, which March has as well.
		{"2014-01-30", "2014-01-30 2014-01-31 2014-02-01 2014-03-01 2014-03-30", Rule{Frequency: Monthly, Skip: Forward, Count: 5, ByMonthDay: []int{1, 30, 31}, ByMonth: []int{1, 2, 3}}},
	} {
		if got := strings.Join(expand(t, tc.rule, local(t, tc.start), 10), " "); got != tc.want {
			t.Errorf("%+v:\n got %s\nwant %s", tc.rule, got, tc.want)
		}
	}
}

// TestSeek: a search far from the start finds the same occurrences.
func TestSeek(t *testing.T) {
	for _, r := range []Rule{
		{Frequency: Yearly}, {Frequency: Monthly, Interval: 5, Skip: Forward, ByMonthDay: []int{31}}, {Frequency: Weekly, Interval: 3},
		{Frequency: Daily, Interval: 7}, {Frequency: Hourly, Interval: 5}, {Frequency: Minutely, Interval: 77, ByHour: []int{3}},
	} {
		all, _ := New(r, local(t, "2020-01-31"))
		far, _ := New(r, local(t, "2020-01-31"))
		from, to := local(t, "2024-06-01"), local(t, "2026-06-01")
		far.Seek(from)

		collect := func(i *Iterator) []caltime.Local {
			var out []caltime.Local

			for l, ok := i.Next(); ok && l < to; l, ok = i.Next() {
				if l >= from {
					out = append(out, l)
				}
			}

			return out
		}

		if a, b := collect(all), collect(far); len(a) == 0 || !slices.Equal(a, b) {
			t.Errorf("%+v: %d occurrences, %d after Seek", r, len(a), len(b))
		}
	}
}

func TestLimits(t *testing.T) {
	start := local(t, "2027-01-01")

	for name, r := range map[string]Rule{
		"never matches":   {Frequency: Secondly, ByMonth: []int{2}, ByMonthDay: []int{30}},
		"30 February":     {Frequency: Yearly, ByMonth: []int{2}, ByMonthDay: []int{30}},
		"every second":    {Frequency: Yearly, ByHour: seq(24), ByMinute: seq(60), BySecond: seq(60), ByDay: []NDay{{Day: mo}}},
		"no such seconds": {Frequency: Minutely, BySecond: []int{60}},
	} {
		i, err := New(r, start)
		if err != nil {
			t.Fatal(err)
		}

		if l, ok := i.Next(); !ok || l != start {
			t.Errorf("%s: the start is no occurrence", name)
		}

		if l, ok := i.Next(); ok {
			t.Errorf("%s: %s", name, l)
		}

		if err := i.Err(); err != nil && !errors.Is(err, ErrEffort) {
			t.Errorf("%s: %v", name, err)
		}
	}

	for _, r := range []Rule{
		{Interval: -1}, {Count: 1, Until: &start}, {ByMonth: []int{13}}, {ByMonthDay: []int{0}}, {ByHour: []int{24}}, {ByDay: []NDay{{Day: 7}}}, {Frequency: 9},
	} {
		if _, err := New(r, start); err == nil {
			t.Errorf("accepted: %+v", r)
		}
	}

	// The end before the start still leaves the start.
	if got := expand(t, Rule{Frequency: Daily, Until: until(t, "2026-01-01")}, start, 5); len(got) != 1 {
		t.Error(got)
	}
}

func seq(n int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = i
	}

	return s
}
