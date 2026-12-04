package models

import (
	"errors"
	"testing"
	"time"
)

var riyadh = time.FixedZone("AST", 3*60*60)

// 2026-12-02 is a Wednesday.
func at(day, hour, min int) time.Time {
	return time.Date(2026, 12, day, hour, min, 0, 0, riyadh)
}

func TestDishTimesNormalize(t *testing.T) {
	got, err := DishTimes{
		Slots: []TimeSlot{{" 19:00", "23:00"}, {"09:00", "11:30"}},
		Days:  []string{"FRI", "mon", "mon"},
	}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.Slots[0].From != "09:00" || got.Slots[1].From != "19:00" {
		t.Errorf("slots not sorted: %+v", got.Slots)
	}
	if len(got.Days) != 2 || got.Days[0] != "mon" || got.Days[1] != "fri" {
		t.Errorf("days = %v, want [mon fri]", got.Days)
	}

	all, err := DishTimes{Slots: []TimeSlot{{"09:00", "10:00"}},
		Days: []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}}.Normalize()
	if err != nil || len(all.Days) != 0 {
		t.Errorf("whole week should become no day limit: %v %v", all.Days, err)
	}

	bad := []DishTimes{
		{},
		{Slots: []TimeSlot{{"9:00", "11:00"}}},
		{Slots: []TimeSlot{{"09:00", "09:00"}}},
		{Slots: []TimeSlot{{"25:00", "26:00"}}},
		{Slots: []TimeSlot{{"09:60", "10:00"}}},
		{Slots: []TimeSlot{{"24:00", "02:00"}}},
		{Slots: []TimeSlot{{"09:00", "10:00"}}, Days: []string{"someday"}},
		{Slots: make([]TimeSlot, MaxDishSlots+1)},
	}
	for i, b := range bad {
		if _, err := b.Normalize(); !errors.Is(err, ErrInvalidDishTimes) {
			t.Errorf("case %d: want ErrInvalidDishTimes, got %v", i, err)
		}
	}
	if _, err := (DishTimes{Slots: []TimeSlot{{"19:00", "24:00"}}}).Normalize(); err != nil {
		t.Errorf("24:00 as an end should be allowed: %v", err)
	}
}

func TestDishTimesAvailableAt(t *testing.T) {
	lunch := DishTimes{Slots: []TimeSlot{{"12:00", "16:00"}}}
	cases := []struct {
		when time.Time
		want bool
	}{
		{at(2, 11, 59), false},
		{at(2, 12, 0), true},
		{at(2, 15, 59), true},
		{at(2, 16, 0), false},
	}
	for _, c := range cases {
		if got := lunch.AvailableAt(c.when, riyadh); got != c.want {
			t.Errorf("lunch at %v = %v, want %v", c.when, got, c.want)
		}
	}
	// The same instant given in UTC is judged in the market zone.
	if !lunch.AvailableAt(at(2, 13, 0).UTC(), riyadh) {
		t.Error("UTC time not converted to market time")
	}

	weekdays := DishTimes{Slots: []TimeSlot{{"12:00", "16:00"}}, Days: []string{"mon", "tue", "wed", "thu", "fri"}}
	if !weekdays.AvailableAt(at(2, 13, 0), riyadh) { // Wednesday
		t.Error("weekday lunch should be on Wednesday")
	}
	if weekdays.AvailableAt(at(5, 13, 0), riyadh) { // Saturday
		t.Error("weekday lunch should be off on Saturday")
	}

	late := DishTimes{Slots: []TimeSlot{{"22:00", "02:00"}}, Days: []string{"fri"}}
	if !late.AvailableAt(at(4, 23, 0), riyadh) { // Friday night
		t.Error("late slot should be on Friday 23:00")
	}
	if !late.AvailableAt(at(5, 1, 0), riyadh) { // Saturday 01:00, Friday's slot
		t.Error("late slot should still be on just after midnight")
	}
	if late.AvailableAt(at(6, 1, 0), riyadh) { // Sunday 01:00, Saturday has no slot
		t.Error("late slot should be off after a day without it")
	}

	var none DishTimes
	if !none.AvailableAt(at(2, 3, 0), riyadh) {
		t.Error("no times means always")
	}
}

func TestAvailabilityNextStart(t *testing.T) {
	meals := DishTimes{Slots: []TimeSlot{{"09:00", "11:30"}, {"19:00", "23:00"}}}

	a := Availability(&meals, at(2, 13, 0), riyadh)
	if a.AvailableNow || a.AvailableFrom != "19:00" || a.AvailableFromDay != "" {
		t.Errorf("afternoon: %+v, want from 19:00 today", a)
	}
	a = Availability(&meals, at(2, 23, 30), riyadh)
	if a.AvailableNow || a.AvailableFrom != "09:00" || a.AvailableFromDay != "thu" {
		t.Errorf("late night: %+v, want 09:00 thu", a)
	}
	a = Availability(&meals, at(2, 10, 0), riyadh)
	if !a.AvailableNow || a.AvailableFrom != "" {
		t.Errorf("breakfast: %+v, want available now", a)
	}
	if a := Availability(nil, at(2, 3, 0), riyadh); !a.AvailableNow {
		t.Error("nil times means available")
	}

	weekend := DishTimes{Slots: []TimeSlot{{"10:00", "14:00"}}, Days: []string{"fri", "sat"}}
	a = Availability(&weekend, at(2, 13, 0), riyadh)
	if a.AvailableFrom != "10:00" || a.AvailableFromDay != "fri" {
		t.Errorf("weekend brunch: %+v, want 10:00 fri", a)
	}
}

func TestParseDishTimes(t *testing.T) {
	for _, raw := range []string{"", "null", "{}", `{"slots":[]}`} {
		got, err := ParseDishTimes([]byte(raw))
		if err != nil || got != nil {
			t.Errorf("%q: got %v %v, want nil", raw, got, err)
		}
	}
	got, err := ParseDishTimes([]byte(`{"slots":[{"from":"12:00","to":"16:00"}],"days":["mon"]}`))
	if err != nil || got == nil || got.Slots[0].To != "16:00" || got.Days[0] != "mon" {
		t.Errorf("parse: %+v %v", got, err)
	}
}

func TestMarketLocation(t *testing.T) {
	if MarketLocation() == nil {
		t.Fatal("no market location")
	}
}
