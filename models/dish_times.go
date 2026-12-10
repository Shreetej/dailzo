package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the container image has no zoneinfo; embed it
)

// DishTimes limits when customers can order a dish ("breakfast only").
// A dish with no DishTimes can be ordered whenever the shop is open.
//
// Stored as JSON in food_products.available_times:
//
//	{"slots":[{"from":"12:00","to":"16:00"}],"days":["mon","tue"]}
//
// Days empty means every day. A slot whose "to" is earlier than its "from"
// runs past midnight (22:00–02:00) and belongs to the day it starts on.
type DishTimes struct {
	Slots []TimeSlot `json:"slots"`
	Days  []string   `json:"days,omitempty"`
}

// TimeSlot is one window, "HH:MM" in the market's local time.
type TimeSlot struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// MaxDishSlots caps how many windows one dish can have.
const MaxDishSlots = 6

// ErrInvalidDishTimes is wrapped by every validation failure.
var ErrInvalidDishTimes = errors.New("invalid dish times")

var dayKeys = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func dayIndex(d string) int {
	for i, k := range dayKeys {
		if k == d {
			return i
		}
	}
	return -1
}

// parseClock turns "HH:MM" into minutes after midnight. "24:00" is allowed
// as an end time meaning midnight.
func parseClock(s string) (int, error) {
	var h, m int
	if len(s) != 5 || s[2] != ':' {
		return 0, fmt.Errorf("%w: time %q must look like 09:30", ErrInvalidDishTimes, s)
	}
	if _, err := fmt.Sscanf(s, "%02d:%02d", &h, &m); err != nil {
		return 0, fmt.Errorf("%w: time %q must look like 09:30", ErrInvalidDishTimes, s)
	}
	if h < 0 || m < 0 || m > 59 || h > 24 || (h == 24 && m != 0) {
		return 0, fmt.Errorf("%w: time %q is not a time of day", ErrInvalidDishTimes, s)
	}
	return h*60 + m, nil
}

// Normalize checks the times and returns a clean copy: days lower-cased,
// de-duplicated and in week order (an all-week list becomes empty), slots
// sorted by start.
func (t DishTimes) Normalize() (DishTimes, error) {
	if len(t.Slots) == 0 {
		return DishTimes{}, fmt.Errorf("%w: add at least one time", ErrInvalidDishTimes)
	}
	if len(t.Slots) > MaxDishSlots {
		return DishTimes{}, fmt.Errorf("%w: at most %d times", ErrInvalidDishTimes, MaxDishSlots)
	}
	out := DishTimes{}
	for _, s := range t.Slots {
		s.From, s.To = strings.TrimSpace(s.From), strings.TrimSpace(s.To)
		from, err := parseClock(s.From)
		if err != nil {
			return DishTimes{}, err
		}
		to, err := parseClock(s.To)
		if err != nil {
			return DishTimes{}, err
		}
		if from == to || from == 24*60 {
			return DishTimes{}, fmt.Errorf("%w: %s to %s is not a time window", ErrInvalidDishTimes, s.From, s.To)
		}
		out.Slots = append(out.Slots, s)
	}
	sort.SliceStable(out.Slots, func(i, j int) bool { return out.Slots[i].From < out.Slots[j].From })

	seen := map[int]bool{}
	for _, d := range t.Days {
		i := dayIndex(strings.ToLower(strings.TrimSpace(d)))
		if i < 0 {
			return DishTimes{}, fmt.Errorf("%w: unknown day %q", ErrInvalidDishTimes, d)
		}
		seen[i] = true
	}
	if len(seen) < 7 {
		for i, k := range dayKeys {
			if seen[i] {
				out.Days = append(out.Days, k)
			}
		}
	}
	return out, nil
}

func (t DishTimes) onDay(weekday time.Weekday) bool {
	if len(t.Days) == 0 {
		return true
	}
	for _, d := range t.Days {
		if dayIndex(d) == int(weekday) {
			return true
		}
	}
	return false
}

// AvailableAt says whether the dish can be ordered at now (any zone; it is
// converted to loc).
func (t DishTimes) AvailableAt(now time.Time, loc *time.Location) bool {
	if len(t.Slots) == 0 {
		return true
	}
	now = now.In(loc)
	mins := now.Hour()*60 + now.Minute()
	yesterday := now.AddDate(0, 0, -1).Weekday()
	for _, s := range t.Slots {
		from, err1 := parseClock(s.From)
		to, err2 := parseClock(s.To)
		if err1 != nil || err2 != nil {
			continue
		}
		if from < to {
			if t.onDay(now.Weekday()) && mins >= from && mins < to {
				return true
			}
			continue
		}
		// Runs past midnight: the evening part today, or the early-morning
		// tail of a window that started yesterday.
		if t.onDay(now.Weekday()) && mins >= from {
			return true
		}
		if t.onDay(yesterday) && mins < to {
			return true
		}
	}
	return false
}

// NextStart is the next time the dish can be ordered after now, looking up
// to a week ahead. ok is false when it is available now or never.
func (t DishTimes) NextStart(now time.Time, loc *time.Location) (next time.Time, ok bool) {
	if len(t.Slots) == 0 || t.AvailableAt(now, loc) {
		return time.Time{}, false
	}
	now = now.In(loc)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	for d := 0; d <= 7; d++ {
		date := day.AddDate(0, 0, d)
		if !t.onDay(date.Weekday()) {
			continue
		}
		for _, s := range t.Slots { // sorted by start
			from, err := parseClock(s.From)
			if err != nil {
				continue
			}
			start := date.Add(time.Duration(from) * time.Minute)
			if start.After(now) {
				return start, true
			}
		}
	}
	return time.Time{}, false
}

// ParseDishTimes reads the stored JSON; empty or null means no limit (nil).
func ParseDishTimes(raw []byte) (*DishTimes, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "{}" {
		return nil, nil
	}
	var t DishTimes
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("read dish times: %w", err)
	}
	if len(t.Slots) == 0 {
		return nil, nil
	}
	return &t, nil
}

// DishAvailability is what the apps are told about a dish right now.
type DishAvailability struct {
	AvailableNow bool `json:"available_now"`
	// AvailableFrom is the next start ("12:00") when not available now;
	// AvailableFromDay is that day ("mon") when it is not today.
	AvailableFrom    string `json:"available_from,omitempty"`
	AvailableFromDay string `json:"available_from_day,omitempty"`
}

// Availability works out DishAvailability for times (nil: always).
func Availability(times *DishTimes, now time.Time, loc *time.Location) DishAvailability {
	if times == nil || times.AvailableAt(now, loc) {
		return DishAvailability{AvailableNow: true}
	}
	a := DishAvailability{}
	if next, ok := times.NextStart(now, loc); ok {
		a.AvailableFrom = next.Format("15:04")
		local := now.In(loc)
		if next.YearDay() != local.YearDay() || next.Year() != local.Year() {
			a.AvailableFromDay = dayKeys[next.Weekday()]
		}
	}
	return a
}

var (
	marketLocOnce sync.Once
	marketLoc     *time.Location
)

// MarketZone is the market's time zone name: MARKET_TIMEZONE, or
// Asia/Riyadh.
func MarketZone() string {
	if name := strings.TrimSpace(os.Getenv("MARKET_TIMEZONE")); name != "" {
		return name
	}
	return "Asia/Riyadh"
}

// MarketLocation is the time zone dish times are written in: MARKET_TIMEZONE,
// or Asia/Riyadh (the zone the payout reconciliation already runs in).
// Outlets don't store a zone of their own yet.
func MarketLocation() *time.Location {
	marketLocOnce.Do(func() {
		loc, err := time.LoadLocation(MarketZone())
		if err != nil {
			loc = time.FixedZone("AST", 3*60*60)
		}
		marketLoc = loc
	})
	return marketLoc
}
