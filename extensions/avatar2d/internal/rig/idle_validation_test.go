package rig

import (
	"encoding/json"
	"image/color"
	"math"
	"path/filepath"
	"testing"
)

func TestLoadRejectsMalformedIdleValues(t *testing.T) {
	cases := []struct {
		name string
		idle any
		want string
	}{
		{"negative hair lag", Doc{"hair_lag_frames": float64(-1)}, "idle.hair_lag_frames"},
		{"huge hair lag", Doc{"hair_lag_frames": float64(1e9)}, "idle.hair_lag_frames"},
		{"zero drift period", Doc{"drift_period_s": float64(0)}, "idle.drift_period_s"},
		{"subnormal drift period", Doc{"drift_period_s": float64(1e-310)}, "idle.drift_period_s"},
		{"zero breath period", Doc{"breath_period_s": []float64{0, 0}}, "idle.breath_period_s"},
		{"subnormal breath period", Doc{"breath_period_s": []float64{1e-310, 1e-310}}, "idle.breath_period_s"},
		{"subnormal sway periods", Doc{"sway_periods_s": []float64{1e-310, 1e-310}}, "idle.sway_periods_s"},
		{"inverted sway periods", Doc{"sway_periods_s": []float64{3, 2}}, "idle.sway_periods_s"},
		{"inverted blink range", Doc{"blink_every_s": []float64{5, 2}}, "idle.blink_every_s"},
		{"huge bob", Doc{"bob_px": float64(1e308)}, "idle.bob_px"},
		{"huge gaze idle", Doc{"gaze_idle": []float64{1e308, 0}}, "idle.gaze_idle"},
		{"huge drift", Doc{"drift_px": float64(1e308)}, "idle.drift_px"},
		{"overflowing number", json.RawMessage(`{"drift_px":1e309}`), "idle.drift_px"},
		{"overflowing unknown key", json.RawMessage(`{"future_field":1e309}`), "idle.future_field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := pkTestNew(t)
			b.doc["idle"] = tc.idle
			b.save()
			if _, err := Load(b.dir); err == nil {
				t.Fatalf("Load accepted malformed idle: %v", tc.idle)
			} else {
				pkTestFatalErr(t, err, tc.want)
			}
		})
	}
	// A valid idle object still loads.
	b := pkTestNew(t)
	b.doc["idle"] = Doc{
		"blink_every_s":   []float64{3, 6},
		"breath_period_s": []float64{3.6, 4.8},
		"drift_period_s":  float64(9.7),
		"hair_lag_frames": float64(5),
	}
	b.save()
	if _, err := Load(b.dir); err != nil {
		t.Fatalf("valid idle rejected: %v", err)
	}
}

func TestAnimatorSanitizesMalformedIdle(t *testing.T) {
	p := anTestPack()
	p.Spec["variants"] = []any{Doc{"id": "base", "label": "Base", "base": "base.png"}}
	p.Spec["idle"] = Doc{
		"hair_lag_frames": float64(-1),
		"drift_period_s":  float64(1e-310),
		"breath_period_s": []any{float64(1e-310), float64(1e-310)},
		"sway_periods_s":  []any{float64(1e-310), float64(1e-310)},
		"drift_px":        math.Inf(1),
		"bob_px":          float64(1e308),
		"gaze_idle":       []any{float64(1e308), float64(1e308)},
		"double_blink":    math.NaN(),
	}
	a := NewAnimator(p, 25, 1, 0)
	for name, v := range map[string]float64{
		"double_blink": a.p.doubleBlink, "breath_lo": a.p.breathPeriod[0], "breath_hi": a.p.breathPeriod[1],
		"sway_lo": a.p.swayPeriods[0], "drift_period": a.p.driftPeriodS, "hair_lag": a.p.hairLagFrames,
		"bob": a.p.bobPx, "gaze_x": a.p.gazeIdle[0], "gaze_y": a.p.gazeIdle[1],
	} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("idle field %s was not sanitized: %v", name, v)
		}
	}
	if a.p.breathPeriod[0] <= 0 || a.p.swayPeriods[0] <= 0 || a.p.driftPeriodS <= 0 || a.p.hairLagFrames < 0 || a.p.bobPx > 10000 || a.p.gazeIdle[0] > 100 {
		t.Fatalf("idle bounds not applied: %+v", a.p)
	}
	r := NewRenderer(p)
	for i := 0; i < 3; i++ {
		st := a.Step("A", 0.5)
		for name, v := range map[string]float64{
			"eyes": st.Eyes, "breath": st.Breath, "roll": st.HeadRoll, "yaw": st.HeadYaw,
			"pitch": st.HeadPitch, "lift": st.HeadLift, "shift_x": st.Shift[0], "shift_y": st.Shift[1],
			"hair_x": st.HairLag[0], "hair_y": st.HairLag[1],
		} {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("frame %d: %s = %v", i, name, v)
			}
		}
		_ = r.Render(st)
	}
}

func TestPackRectOverflowRejected(t *testing.T) {
	const maxInt = int(^uint(0) >> 1)
	cases := []struct {
		name string
		mut  func(*pkTestBuilder)
		want string
	}{
		{
			name: "eyes rect",
			mut: func(b *pkTestBuilder) {
				eyes := pkDoc(pkDoc(b.doc["parts"])["eyes"])
				eyes["rect"] = []int{maxInt, 0, 1, 1}
				for _, s := range []string{"open", "half", "closed"} {
					pkTestSolidPNG(b.t, filepath.Join(b.dir, "eyes", s+".png"), 1, 1, color.NRGBA{A: 255})
				}
			},
			want: "parts.eyes[0].rect",
		},
		{
			name: "mouth rect",
			mut: func(b *pkTestBuilder) {
				mouth := pkDoc(pkDoc(b.doc["parts"])["mouth"])
				mouth["rect"] = []int{maxInt, 0, 1, 1}
				for _, s := range []string{"X", "A", "I", "U", "E", "O"} {
					pkTestSolidPNG(b.t, filepath.Join(b.dir, "mouth", s+".png"), 1, 1, color.NRGBA{A: 255})
				}
			},
			want: "parts.mouth.rect",
		},
		{
			name: "poster crop",
			mut: func(b *pkTestBuilder) {
				b.doc["poster"] = Doc{"crop": []int{maxInt, 0, 16, 16}}
			},
			want: "poster.crop",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := pkTestNew(t)
			tc.mut(b)
			b.save()
			if _, err := Load(b.dir); err == nil {
				t.Fatalf("Load accepted an overflowing rect")
			} else {
				pkTestFatalErr(t, err, tc.want)
			}
		})
	}
}
