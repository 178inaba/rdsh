package cmd

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/178inaba/rdsh/internal/redash"
)

const (
	secondsPerDay  = 24 * 60 * 60
	secondsPerWeek = 7 * secondsPerDay

	// scheduleTimeLayout and scheduleDateLayout are how Redash stores a
	// schedule's time and end date, and so the only spellings rdsh sends:
	// the server stores whatever it is given, and its scheduler disables a
	// schedule whose values it then fails to parse.
	scheduleTimeLayout = "15:04"
	scheduleDateLayout = "2006-01-02"
)

// scheduleIntervalFlag is --schedule-interval, held in seconds. It is a
// pflag.Value so a value that is no interval at all fails while cobra parses
// the flags, the way timeoutFlag does.
//
// Go's durations stop at hours, and a schedule is mostly days and weeks, so
// a whole number of either is also taken as <n>d or <n>w. formatInterval
// writes them back that way, and every value it writes is one this accepts.
type scheduleIntervalFlag int

func (f scheduleIntervalFlag) String() string {
	if f == 0 {
		return ""
	}
	return formatInterval(int(f))
}

func (scheduleIntervalFlag) Type() string { return "duration" }

func (f *scheduleIntervalFlag) Set(s string) error {
	for suffix, unit := range map[string]int{"d": secondsPerDay, "w": secondsPerWeek} {
		if count, ok := strings.CutSuffix(s, suffix); ok && isDigits(count) {
			// The bound keeps n * unit from wrapping round to a small
			// interval that would then pass as one the instance offers.
			n, err := strconv.Atoi(count)
			if err != nil || n == 0 || n > math.MaxInt/unit {
				return fmt.Errorf("%q is not a positive interval", s)
			}
			*f = scheduleIntervalFlag(n * unit)
			return nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("%q is not an interval such as 30m, 6h, 1d or 2w", s)
	}
	if d <= 0 || d%time.Second != 0 {
		return fmt.Errorf("%q is not a positive whole number of seconds", s)
	}
	*f = scheduleIntervalFlag(d / time.Second)
	return nil
}

// formatInterval writes seconds in the shortest spelling
// scheduleIntervalFlag accepts, which is how the intervals an instance
// offers are listed when one is refused.
func formatInterval(seconds int) string {
	switch {
	case seconds%secondsPerWeek == 0:
		return fmt.Sprintf("%dw", seconds/secondsPerWeek)
	case seconds%secondsPerDay == 0:
		return fmt.Sprintf("%dd", seconds/secondsPerDay)
	}
	var b strings.Builder
	for _, unit := range []struct {
		size int
		name string
	}{{3600, "h"}, {60, "m"}, {1, "s"}} {
		if n := seconds / unit.size; n > 0 {
			fmt.Fprintf(&b, "%d%s", n, unit.name)
			seconds %= unit.size
		}
	}
	return b.String()
}

// scheduleFlagValues is the raw schedule input of one invocation.
type scheduleFlagValues struct {
	interval scheduleIntervalFlag
	time     string
	day      string
	until    string
	// remove is --no-schedule, which only update has.
	remove bool
}

// The flag names, written once because the refusals name them as often as
// the declarations do.
const (
	scheduleIntervalName = "schedule-interval"
	scheduleTimeName     = "schedule-time"
	scheduleDayName      = "schedule-day"
	scheduleUntilName    = "schedule-until"
	noScheduleName       = "no-schedule"
)

// addScheduleFlags declares the schedule flags create and update share, and
// on update the two that only an edit has: clearing the end date and
// removing the schedule altogether.
func addScheduleFlags(cmd *cobra.Command, v *scheduleFlagValues, update bool) {
	flags := cmd.Flags()
	flags.Var(&v.interval, scheduleIntervalName,
		"have Redash execute the query every interval, such as 1h, 1d or 1w; "+
			"one of the intervals the instance offers")
	flags.StringVar(&v.time, scheduleTimeName, "",
		"time of day the scheduled runs happen, HH:MM in UTC (needs an interval of whole days)")
	flags.StringVar(&v.day, scheduleDayName, "",
		"day of the week the scheduled runs happen (needs --schedule-time and an interval of whole weeks)")
	untilUsage := "date the schedule stops, YYYY-MM-DD in UTC"
	if update {
		untilUsage += " (pass an empty string to clear it)"
	}
	flags.StringVar(&v.until, scheduleUntilName, "", untilUsage)
	if update {
		flags.BoolVar(&v.remove, noScheduleName, false, "remove the query's refresh schedule")
		for _, name := range []string{scheduleIntervalName, scheduleTimeName, scheduleDayName, scheduleUntilName} {
			// One pair at a time: a single group of all five would make
			// the --schedule-* flags exclude each other too.
			cmd.MarkFlagsMutuallyExclusive(noScheduleName, name)
		}
	}
}

// scheduleRequest is what one invocation asks of the schedule, checked as
// far as the flags alone allow.
type scheduleRequest struct {
	// replaces says the interval, time and day are given, which replaces
	// all three: the ones not given become null.
	replaces  bool
	interval  int
	time      *string
	dayOfWeek *string
	// untilGiven says --schedule-until was passed; until is then its value,
	// nil for the empty string that clears it.
	untilGiven bool
	until      *string
}

// sets reports whether the invocation sets a schedule, which is what makes
// Redash execute the query on its own from then on.
func (r scheduleRequest) sets() bool { return r.replaces || r.untilGiven }

// readScheduleFlags checks everything about the schedule flags that needs
// neither the server nor the query, so a bad one is refused before anything
// is sent — on create, before a query is left behind.
func readScheduleFlags(cmd *cobra.Command, v scheduleFlagValues, update bool) (scheduleRequest, error) {
	changed := cmd.Flags().Changed
	r := scheduleRequest{
		replaces:   changed(scheduleIntervalName),
		interval:   int(v.interval),
		untilGiven: changed(scheduleUntilName),
	}

	// The time and day only mean something beside an interval. On update
	// that is because the three are replaced as a unit, so a time given on
	// its own would silently drop the interval the query has.
	for _, name := range []string{scheduleTimeName, scheduleDayName} {
		if changed(name) && !r.replaces {
			if update {
				return r, fmt.Errorf("--%s needs --%s alongside it: the interval, time and day "+
					"are replaced together", name, scheduleIntervalName)
			}
			return r, fmt.Errorf("--%s needs --%s", name, scheduleIntervalName)
		}
	}
	if !update && r.untilGiven && !r.replaces {
		return r, fmt.Errorf("--%s needs --%s", scheduleUntilName, scheduleIntervalName)
	}

	if changed(scheduleTimeName) {
		if !isScheduleTime(v.time) {
			return r, fmt.Errorf("--%s %q is not a time of day written as HH:MM", scheduleTimeName, v.time)
		}
		// Stricter than the Redash UI, which offers a time for any interval
		// of a day or more: with a time set, the scheduler advances by
		// interval / 86400 days, and a fractional count of them is not a
		// schedule anyone would pick.
		if r.interval%secondsPerDay != 0 {
			return r, fmt.Errorf("--%s needs an interval of a whole number of days, not %s",
				scheduleTimeName, formatInterval(r.interval))
		}
		r.time = &v.time
	}
	if changed(scheduleDayName) {
		day, err := weekdayName(v.day)
		if err != nil {
			return r, err
		}
		if r.interval%secondsPerWeek != 0 {
			return r, fmt.Errorf("--%s needs an interval of a whole number of weeks, not %s",
				scheduleDayName, formatInterval(r.interval))
		}
		if r.time == nil {
			return r, fmt.Errorf("--%s needs --%s: the scheduler pins a weekly run to a time of day",
				scheduleDayName, scheduleTimeName)
		}
		r.dayOfWeek = &day
	}

	if r.untilGiven {
		if v.until == "" {
			if !update {
				return r, fmt.Errorf("--%s is empty; pass the date the schedule stops, or leave it out",
					scheduleUntilName)
			}
		} else {
			if !isScheduleDate(v.until) {
				return r, fmt.Errorf("--%s %q is not a date written as YYYY-MM-DD", scheduleUntilName, v.until)
			}
			if today, ok := untilAhead(v.until); !ok {
				return r, fmt.Errorf("--%s %s is not after today (%s, UTC), so the schedule would never run",
					scheduleUntilName, v.until, today)
			}
			r.until = &v.until
		}
	}
	return r, nil
}

// isScheduleTime and isScheduleDate are what rdsh sends a schedule's time
// and end date as, and so also what it accepts back from a stored schedule:
// the two have to agree, or a value read back could be one rdsh would never
// have sent. The length check is what refuses 9:00, which the layout alone
// would parse.
func isScheduleTime(s string) bool {
	_, err := time.Parse(scheduleTimeLayout, s)
	return err == nil && len(s) == len(scheduleTimeLayout)
}

func isScheduleDate(s string) bool {
	_, err := time.Parse(scheduleDateLayout, s)
	return err == nil
}

// weekdayName reads a day of the week in any case and spells it the way
// Python's calendar.day_name does, which is what the scheduler compares
// against — and what time.Weekday's names happen to be.
func weekdayName(s string) (string, error) {
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.EqualFold(s, d.String()) {
			return d.String(), nil
		}
	}
	return "", fmt.Errorf("--%s %q is not a day of the week; pass its English name, such as monday",
		scheduleDayName, s)
}

// untilAhead reports whether an end date is after today in UTC, the zone the
// scheduler compares it in, and returns today for the refusal to name. A
// schedule sent with one that is not would never run, and a periodic task
// on the server clears it shortly after.
func untilAhead(until string) (string, bool) {
	today := time.Now().UTC().Format(scheduleDateLayout)
	// Comparing the text is comparing the dates: both are YYYY-MM-DD.
	return today, until > today
}

// compose returns the schedule to send, from the request and the schedule
// the query has now — nil on create. The two readings of current differ on
// purpose: an invocation that replaces the interval, time and day only
// carries the end date over, and so reads nothing else; one that changes
// only the end date sends everything else back as it was, and so has to be
// able to read all of it.
func (r scheduleRequest) compose(current jsontext.Value) (*redash.Schedule, error) {
	if !r.replaces {
		stored, err := readStoredSchedule(current)
		if err != nil {
			return nil, err
		}
		stored.Until = r.until
		return stored, nil
	}

	s := &redash.Schedule{Interval: r.interval, Time: r.time, DayOfWeek: r.dayOfWeek, Until: r.until}
	if !r.untilGiven {
		s.Until = storedUntil(current)
		if s.Until != nil {
			if today, ok := untilAhead(*s.Until); !ok {
				return nil, fmt.Errorf("the query's schedule ends on %s, which is not after today (%s, UTC), "+
					`so the new one would never run; pass --%s with a later date, or --%s "" to drop the end date`,
					*s.Until, today, scheduleUntilName, scheduleUntilName)
			}
		}
	}
	return s, nil
}

// storedUntil reads the end date a schedule being replaced carries over.
// Anything it cannot read as a date is dropped rather than refused, because
// replacing the interval, time and day is how a schedule stored in a shape
// rdsh does not expect is repaired.
func storedUntil(current jsontext.Value) *string {
	var stored struct {
		Until *string `json:"until"`
	}
	if json.Unmarshal(current, &stored) != nil || stored.Until == nil || !isScheduleDate(*stored.Until) {
		return nil
	}
	return stored.Until
}

// readStoredSchedule reads the schedule a change of the end date alone
// sends back. It is strict where storedUntil is lenient: every other value
// goes back as it was, so a value rdsh cannot vouch for would be sent again,
// and the server would disable the schedule over it again without a word.
func readStoredSchedule(current jsontext.Value) (*redash.Schedule, error) {
	noSchedule := fmt.Errorf("the query has no schedule whose end date --%s could change; "+
		"set one starting from --%s", scheduleUntilName, scheduleIntervalName)
	unreadable := fmt.Errorf("the query's schedule is stored in a shape rdsh cannot read (%s); "+
		"set it again starting from --%s", current, scheduleIntervalName)

	if len(current) == 0 || current.Kind() == 'n' {
		return nil, noSchedule
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(current, &fields); err != nil {
		return nil, unreadable
	}
	// Ahead of the shape check: a disabled schedule is one the server
	// already failed on, and sending its values back would quietly switch it
	// on again over whatever made it fail.
	if disabled, ok := fields["disabled"]; ok && disabled.Kind() == 't' {
		return nil, fmt.Errorf("the query's schedule was disabled by Redash, so it no longer runs; "+
			"set it again starting from --%s", scheduleIntervalName)
	}

	keys := []string{"interval", "time", "day_of_week", "until"}
	allNull := true
	for _, key := range keys {
		value, ok := fields[key]
		if !ok {
			return nil, unreadable
		}
		allNull = allNull && value.Kind() == 'n'
	}
	// The scheduler skips a schedule whose values are all null, so it is no
	// schedule at all.
	if allNull {
		return nil, noSchedule
	}

	var s redash.Schedule
	if fields["interval"].Kind() != '0' || json.Unmarshal(fields["interval"], &s.Interval) != nil || s.Interval <= 0 {
		return nil, unreadable
	}
	for _, f := range []struct {
		key   string
		dst   **string
		valid func(string) bool
	}{
		{"time", &s.Time, isScheduleTime},
		{"day_of_week", &s.DayOfWeek, func(v string) bool {
			day, err := weekdayName(v)
			return err == nil && day == v
		}},
		{"until", &s.Until, isScheduleDate},
	} {
		value := fields[f.key]
		if value.Kind() == 'n' {
			continue
		}
		var text string
		if value.Kind() != '"' || json.Unmarshal(value, &text) != nil || !f.valid(text) {
			return nil, unreadable
		}
		*f.dst = &text
	}
	return &s, nil
}

// checkScheduleInterval holds an interval to the ones the instance offers.
// The server does not enforce that list and the Redash UI does, so an
// administrator who narrowed it — to spare the warehouse — would otherwise
// be bypassed through the API.
func checkScheduleInterval(ctx context.Context, client *redash.Client, interval int,
	timeout time.Duration) error {
	offered, err := client.QueryRefreshIntervals(ctx)
	if err != nil {
		return timeoutOr(err, timeout, "the refresh interval lookup")
	}
	if slices.Contains(offered, interval) {
		return nil
	}
	allowed := make([]string, len(offered))
	for i, seconds := range offered {
		allowed[i] = formatInterval(seconds)
	}
	return fmt.Errorf("--%s %s is not an interval this Redash instance offers; pass one of %s",
		scheduleIntervalName, formatInterval(interval), strings.Join(allowed, ", "))
}
