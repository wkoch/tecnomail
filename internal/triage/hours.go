package triage

import (
	"errors"
	"fmt"
	"time"
)

type Hours struct {
	StartMinute int
	EndMinute   int
}

func ParseHours(start, end string) (Hours, error) {
	const layout = "15:04"
	first, startErr := time.Parse(layout, start)
	last, endErr := time.Parse(layout, end)
	if startErr != nil || endErr != nil || first.Format(layout) != start || last.Format(layout) != end {
		return Hours{}, errors.New("Informe os horários no formato HH:MM, entre 00:00 e 23:59.")
	}
	hours := Hours{StartMinute: minuteOfDay(first), EndMinute: minuteOfDay(last)}
	if !hours.Valid() {
		return Hours{}, errors.New("O horário de fim deve ser posterior ao horário de início, no mesmo dia.")
	}
	return hours, nil
}

// Effective supplies the default for vaults created before hours were configurable.
func (h Hours) Effective() Hours {
	if h == (Hours{}) {
		return Hours{StartMinute: 8 * 60, EndMinute: 18 * 60}
	}
	return h
}

func (h Hours) Valid() bool {
	return h.StartMinute >= 0 && h.EndMinute < 24*60 && h.StartMinute < h.EndMinute
}

func (h Hours) StartTime() string { return formatMinute(h.StartMinute) }
func (h Hours) EndTime() string   { return formatMinute(h.EndMinute) }

func (h Hours) CanActivate(now time.Time) bool {
	return h.Valid() && now.Weekday() >= time.Monday && now.Weekday() <= time.Friday &&
		minuteOfDay(now) < h.EndMinute
}

func (h Hours) InHours(now time.Time) bool {
	return h.CanActivate(now) && minuteOfDay(now) >= h.StartMinute
}

func (h Hours) EndAt(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), h.EndMinute/60, h.EndMinute%60, 0, 0, now.Location())
}

func minuteOfDay(now time.Time) int { return now.Hour()*60 + now.Minute() }

func formatMinute(minute int) string {
	return fmt.Sprintf("%02d:%02d", minute/60, minute%60)
}
