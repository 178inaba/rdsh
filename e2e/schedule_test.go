//go:build e2e

package e2e

import (
	"encoding/json/v2"
	"reflect"
	"strconv"
	"testing"
)

// TestScheduleSurvivesARoundTrip covers what the fake cannot be wrong about
// for schedules: that Redash accepts and stores the schedule rdsh sends, and
// that /api/config carries the intervals where rdsh reads them — a create
// with --schedule-interval is refused without them.
//
// The sandbox runs Redash's scheduler and its volume outlives the run, so
// the schedule is removed again before the test ends: a query left
// scheduled would keep executing against the sandbox for good.
func TestScheduleSurvivesARoundTrip(t *testing.T) {
	created := runRdsh(t, "query", "create",
		"--name", uniqueName(t),
		"--data-source", dataSource,
		"--schedule-interval", "1d", "--schedule-time", "09:00",
		// The SQL begins with the nonce's line comment, which pflag would
		// otherwise read as a flag.
		"--", nonced(t, "SELECT 1"))
	created.assertExit(t, 0)
	id := strconv.Itoa(queryID(t, created.stdout))
	t.Cleanup(func() {
		// Through rdsh rather than the API: t.Context(), which the API
		// helpers use, is already cancelled by the time cleanup runs.
		runRdsh(t, "query", "update", id, "--no-schedule").assertExit(t, 0)
		if got := shownSchedule(t, id); got != nil {
			t.Errorf("schedule after --no-schedule = %v, want null", got)
		}
	})

	want := map[string]any{"interval": float64(86400), "time": "09:00", "day_of_week": nil, "until": nil}
	if got := shownSchedule(t, id); !reflect.DeepEqual(got, want) {
		t.Errorf("schedule = %v, want %v", got, want)
	}

	runRdsh(t, "query", "update", id,
		"--schedule-interval", "1w", "--schedule-time", "09:00", "--schedule-day", "monday",
		"--schedule-until", "2099-01-01").assertExit(t, 0)
	want = map[string]any{"interval": float64(604800), "time": "09:00", "day_of_week": "Monday", "until": "2099-01-01"}
	if got := shownSchedule(t, id); !reflect.DeepEqual(got, want) {
		t.Errorf("schedule = %v, want %v", got, want)
	}
}

// shownSchedule reads the schedule back the way a caller would, through
// `rdsh query show --format json`. It is decoded rather than compared as
// text because Redash keeps it in a JSONB column, which orders an object's
// keys its own way.
func shownSchedule(t *testing.T, id string) any {
	t.Helper()
	shown := runRdsh(t, "query", "show", id, "--format", "json")
	shown.assertExit(t, 0)
	var query struct {
		Schedule any `json:"schedule"`
	}
	if err := json.Unmarshal([]byte(shown.stdout), &query); err != nil {
		t.Fatalf("query show printed JSON that does not parse: %v\n%s", err, shown.stdout)
	}
	return query.Schedule
}
