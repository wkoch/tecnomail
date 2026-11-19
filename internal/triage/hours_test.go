package triage

import "testing"

func TestParseHours(t *testing.T) {
	defaults := (Hours{}).Effective()
	if defaults.StartTime() != "08:00" || defaults.EndTime() != "18:00" {
		t.Fatalf("unexpected default hours: %+v", defaults)
	}
	for _, tt := range []struct {
		start, end string
		valid      bool
	}{
		{"00:00", "23:59", true},
		{"07:25", "07:26", true},
		{"18:00", "08:00", false},
		{"08:00", "08:00", false},
		{"23:00", "01:00", false},
		{"-1:00", "18:00", false},
		{"08:00", "24:00", false},
		{"08:00", "23:60", false},
		{"08:00", "18:00:01", false},
		{"8:00", "18:00", false},
		{"", "18:00", false},
	} {
		got, err := ParseHours(tt.start, tt.end)
		if (err == nil) != tt.valid {
			t.Errorf("ParseHours(%q, %q) = %+v, %v", tt.start, tt.end, got, err)
		} else if tt.valid && (got.StartTime() != tt.start || got.EndTime() != tt.end) {
			t.Errorf("valid hours changed: %+v", got)
		}
	}
}
