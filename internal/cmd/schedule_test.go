package cmd

import "testing"

func TestScheduleIntervalFlagSet(t *testing.T) {
	tests := []struct {
		in   string
		want int
	}{
		{"1m", 60},
		{"90s", 90},
		{"1h30m", 5400},
		{"24h", 86400},
		{"1d", 86400},
		{"30d", 2592000},
		{"2w", 1209600},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			var f scheduleIntervalFlag
			if err := f.Set(tt.in); err != nil {
				t.Fatalf("Set(%q) error = %v", tt.in, err)
			}
			if int(f) != tt.want {
				t.Errorf("Set(%q) = %d seconds, want %d", tt.in, int(f), tt.want)
			}
		})
	}
}

func TestScheduleIntervalFlagRejects(t *testing.T) {
	for _, in := range []string{"", "0s", "-1h", "1.5s", "500ms", "d", "1.5d", "-1d", "0w", "daily", "1d12h", "144115188075855873d"} {
		t.Run(in, func(t *testing.T) {
			var f scheduleIntervalFlag
			if err := f.Set(in); err == nil {
				t.Errorf("Set(%q) = %d seconds, want it refused", in, int(f))
			}
		})
	}
}

// TestScheduleIntervalRoundTrip holds the error that lists the allowed
// intervals to what the flag accepts: a value copied out of the refusal has
// to work when passed back verbatim.
func TestScheduleIntervalRoundTrip(t *testing.T) {
	for _, seconds := range defaultRefreshIntervals {
		text := formatInterval(seconds)
		var f scheduleIntervalFlag
		if err := f.Set(text); err != nil {
			t.Errorf("Set(%q) error = %v, want the printed form of %d accepted", text, err, seconds)
			continue
		}
		if int(f) != seconds {
			t.Errorf("Set(%q) = %d seconds, want %d", text, int(f), seconds)
		}
	}
}

func TestFormatIntervalIsShortest(t *testing.T) {
	tests := []struct {
		seconds int
		want    string
	}{
		{60, "1m"},
		{5400, "1h30m"},
		{3661, "1h1m1s"},
		{43200, "12h"},
		{86400, "1d"},
		{2592000, "30d"},
		{604800, "1w"},
		{1209600, "2w"},
	}
	for _, tt := range tests {
		if got := formatInterval(tt.seconds); got != tt.want {
			t.Errorf("formatInterval(%d) = %q, want %q", tt.seconds, got, tt.want)
		}
	}
}
