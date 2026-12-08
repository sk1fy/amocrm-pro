package productplatform

import (
	"testing"
	"time"
)

func TestClassifyLicenseRenewal(t *testing.T) {
	parse := func(day string) time.Time {
		t.Helper()
		parsed, err := time.Parse(time.DateOnly, day)
		mustManager(t, err)
		return parsed
	}
	for _, tc := range []struct {
		name, previous, next, observed, payment, channel string
		months                                           int
	}{
		{"six months", "2026-05-09", "2026-11-09", "2026-04-30", "", "direct", 6},
		{"nine months", "2026-05-09", "2027-02-09", "2026-04-30", "", "direct", 9},
		{"ten months", "2026-05-09", "2027-03-09", "2026-04-30", "", "partner", 10},
		{"month end", "2026-01-31", "2026-11-30", "2026-01-25", "", "partner", 10},
		{"expired with payment", "2026-05-09", "2027-03-20", "2026-05-22", "2026-05-20", "partner", 10},
		{"expired without payment", "2026-05-09", "2027-03-09", "2026-05-22", "", "unknown", 0},
		{"late detection after active renewal", "2026-05-09", "2027-03-09", "2026-05-22", "2026-05-08", "partner", 10},
		{"off by a day", "2026-05-09", "2027-03-10", "2026-04-30", "", "unknown", 0},
		{"different term", "2026-05-09", "2026-08-09", "2026-04-30", "", "unknown", 3},
		{"shortened", "2026-05-09", "2026-04-09", "2026-05-22", "", "unknown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paidAt *time.Time
			if tc.payment != "" {
				paidAt = new(parse(tc.payment))
			}
			months, channel := classifyLicenseRenewal(parse(tc.previous), parse(tc.next), parse(tc.observed), paidAt, time.UTC)
			if channel != tc.channel || tc.months == 0 && months != nil || tc.months > 0 && (months == nil || *months != tc.months) {
				t.Fatalf("got months=%v channel=%q, want %d and %q", months, channel, tc.months, tc.channel)
			}
		})
	}
}
