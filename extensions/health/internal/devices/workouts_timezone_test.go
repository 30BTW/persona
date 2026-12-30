package devices

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestLoadTrainingZoneRejectsSignedOffsetDigits(t *testing.T) {
	instant := time.Date(2026, 12, 23, 0, 30, 0, 0, time.UTC)

	invalid := []string{
		"+-5:-5",
		"+-1:00",
		"--1:00",
		"+05:-3",
		"-05:-3",
		"++5:00",
		"+05:+3",
		"-+5:00",
		"UTC+-1:00",
		"UTC+05:-3",
		"UTC++5:00",
		"+ 5:00",
		"+05: 3",
		"+24:00",
		"-24:00",
		"+08:60",
	}
	for _, raw := range invalid {
		t.Run("reject_"+raw, func(t *testing.T) {
			if loc, err := loadTrainingZone(raw); err == nil {
				_, off := instant.In(loc).Zone()
				t.Fatalf("loadTrainingZone(%q) unexpectedly succeeded with offset=%d", raw, off)
			}
			if day, err := TrainingDayFor(instant, raw, ""); !errors.Is(err, ErrInvalidQuery) {
				t.Fatalf("TrainingDayFor(recordZone=%q) = (%+v, %v), want ErrInvalidQuery", raw, day, err)
			}
			if day, err := TrainingDayFor(instant, "", raw); err == nil || errors.Is(err, ErrInvalidQuery) {
				t.Fatalf("TrainingDayFor(userZone=%q) = (%+v, %v), want an error that is not the report's", raw, day, err)
			}
		})
	}

	valid := []struct {
		zone   string
		offset int
	}{
		{zone: "+00:00", offset: 0},
		{zone: "-00:00", offset: 0},
		{zone: "+08:00", offset: 8 * 3600},
		{zone: "-05:30", offset: -(5*3600 + 30*60)},
		{zone: "+23:59", offset: 23*3600 + 59*60},
		{zone: "-23:59", offset: -(23*3600 + 59*60)},
		{zone: "UTC+09:30", offset: 9*3600 + 30*60},
		{zone: "UTC-04:00", offset: -4 * 3600},
		{zone: "UTC", offset: 0},
		{zone: "Z", offset: 0},
	}
	for _, tc := range valid {
		t.Run("accept_"+tc.zone, func(t *testing.T) {
			day, err := TrainingDayFor(instant, tc.zone, "")
			if err != nil {
				t.Fatalf("TrainingDayFor(%q) error = %v", tc.zone, err)
			}
			if day.OffsetSeconds != tc.offset {
				t.Fatalf("TrainingDayFor(%q) offset = %d, want %d", tc.zone, day.OffsetSeconds, tc.offset)
			}
		})
	}
}

func TestLoadTrainingZoneRapidOffsetSyntax(t *testing.T) {
	instant := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	alphabet := []byte("0123456789+-: ")

	rapid.Check(t, func(rt *rapid.T) {
		withUTC := rapid.Bool().Draw(rt, "withUTC")
		sign := byte('+')
		if rapid.Bool().Draw(rt, "neg") {
			sign = '-'
		}
		h0 := rapid.SampledFrom(alphabet).Draw(rt, "h0")
		h1 := rapid.SampledFrom(alphabet).Draw(rt, "h1")
		m0 := rapid.SampledFrom(alphabet).Draw(rt, "m0")
		m1 := rapid.SampledFrom(alphabet).Draw(rt, "m1")

		raw := string([]byte{sign, h0, h1, ':', m0, m1})
		if withUTC {
			raw = "UTC" + raw
		}

		isDigit := func(b byte) bool { return b >= '0' && b <= '9' }
		validDigits := isDigit(h0) && isDigit(h1) && isDigit(m0) && isDigit(m1)
		var wantValid bool
		var wantOffset int
		if validDigits {
			hh := int(h0-'0')*10 + int(h1-'0')
			mm := int(m0-'0')*10 + int(m1-'0')
			if hh <= 23 && mm <= 59 {
				wantValid = true
				wantOffset = hh*3600 + mm*60
				if sign == '-' {
					wantOffset = -wantOffset
				}
			}
		}

		day, err := TrainingDayFor(instant, raw, "")
		if !wantValid {
			if !errors.Is(err, ErrInvalidQuery) {
				rt.Fatalf("malformed offset %q was accepted: day=%+v err=%v", raw, day, err)
			}
			return
		}
		if err != nil {
			rt.Fatalf("valid offset %q failed: %v", raw, err)
		}
		if day.OffsetSeconds != wantOffset {
			rt.Fatalf("offset %q produced OffsetSeconds=%d, want %d", raw, day.OffsetSeconds, wantOffset)
		}
		trimmed := strings.TrimPrefix(raw, "UTC")
		if day.Timezone != trimmed {
			rt.Fatalf("offset %q produced Timezone=%q, want %q", raw, day.Timezone, trimmed)
		}
		expectedDate := instant.In(time.FixedZone(trimmed, wantOffset)).Format("2006-01-02")
		if day.Date != expectedDate {
			rt.Fatalf("offset %q produced Date=%q, want %q (raw=%s)", raw, day.Date, expectedDate, fmt.Sprint(day))
		}
	})
}
