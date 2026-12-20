package routing

import (
	"math/big"
	"testing"
	"time"
)

func sample(left, clock string, age time.Duration) reading {
	p, _ := new(big.Rat).SetString(left)
	c, _ := new(big.Rat).SetString(clock)
	if c == nil || p == nil {
		return reading{points: p}
	}
	now := time.UnixMilli(1797724800000)
	// A 100 second window represents one second per point.
	ns := new(big.Rat).Mul(c, whole(1e9)).Num().Int64()
	return window(p, now.Add(time.Duration(ns)), now, 100*time.Second, age >= 0 && age <= 15*time.Minute)
}
func good(left, clock string) reading { return sample(left, clock, time.Minute) }

func TestPaceVectors(t *testing.T) {
	for _, tc := range []struct{ left, clock, want string }{
		{"50", "0.001", surplus}, {"10", "0.001", hardFloor}, {"12", "0.001", conserving}, {"50", "0", conserving},
		{"62.5", "50", surplus}, {"62.4", "50", onPace}, {"42.5", "50", onPace}, {"42.4", "50", conserving},
		{"26", "10", surplus}, {"25", "10", onPace}, {"16", "10", onPace}, {"15", "10", conserving}, {"10.1", "10", conserving},
		{"99", "97.4", surplus}, {"93", "95.6", surplus}, {"100", "100", surplus}, {"85", "98", onPace},
		{"95", "100", surplus}, {"94.9", "100", onPace}, {"80", "84", surplus}, {"79.9", "80", onPace},
		{"10", "1", hardFloor}, {"9.9", "1", hardFloor}, {"0", "1", hardFloor},
		{"81.13", "85.4", surplus}, {"81.12", "85.4", onPace}, {"81.14", "85.4", surplus},
		{"35", "28", surplus}, {"34.99", "28", onPace}, {"35.01", "28", surplus},
		{"28.9", "34", onPace}, {"28.89", "34", conserving}, {"28.91", "34", onPace},
	} {
		if got := posture(good(tc.left, tc.clock), reading{}, false, false, 0); got != tc.want {
			t.Errorf("%+v got %s", tc, got)
		}
	}
	for _, tc := range []struct {
		clock string
		pace  int64
	}{{"50", 100}, {"0", 1000}, {"0.001", 1000}} {
		w := good("50", tc.clock)
		if !w.atLeast(tc.pace) || w.atLeast(tc.pace+1) {
			t.Error(tc)
		}
	}
}

func TestExactPaceSweep(t *testing.T) {
	for r := int64(0); r <= 1000; r += 4 {
		for c := int64(2); c <= 1000; c += 2 {
			w := reading{big.NewRat(r, 10), big.NewRat(c, 10), true}
			if w.atLeast(95) != (100*r >= 95*max(c, 50)) {
				t.Fatal(r, c)
			}
		}
	}
	for r := int64(0); r <= 100; r++ {
		for c := int64(0); c <= 1000; c += 5 {
			w := reading{whole(r), big.NewRat(c, 10), c > 0}
			base := posture(w, reading{}, false, false, 0)
			// Independent integer oracle with a 0.05 point clamp instead of five points.
			clamp := max(c*2, 1)
			want := onPace
			switch {
			case r <= 10:
				want = hardFloor
			case c == 0 || r <= 15 || 2000*r < 85*clamp:
				want = conserving
			case r > 25 && 2000*r >= 125*clamp || r >= 80 && 2000*r >= 95*clamp:
				want = surplus
			}
			if base != want {
				t.Fatal(r, c, base, want)
			}
			if r%5 == 0 && c%50 == 0 {
				for f := int64(0); f <= 100; f++ {
					got := posture(w, reading{whole(f), whole(1), true}, true, false, 0)
					if bandOrder[got] < bandOrder[base] || got == hardFloor && r > 10 && f > 10 {
						t.Fatal(r, c, f, got)
					}
				}
			}
		}
	}
}

func TestDamperAndFreshness(t *testing.T) {
	high, normal, low := good("90", "50"), good("50", "50"), good("12", "10")
	for _, week := range []reading{high, normal, low} {
		for _, f := range []string{"10", "1", "0"} {
			if posture(week, good(f, "1"), true, false, 0) != hardFloor {
				t.Error(week, f)
			}
		}
	}
	for _, tc := range []struct {
		week              reading
		five, clock, want string
	}{
		{high, "19", "1", onPace}, {normal, "19", "1", conserving}, {low, "19", "1", conserving}, {low, "15", "1", conserving}, {low, "10.1", "1", conserving},
		{good("5", "10"), "19", "1", hardFloor}, {high, "20", "1", surplus}, {high, "50", "80", onPace}, {high, "56", "80", surplus},
		{high, "15", "80", onPace}, {low, "50", "80", conserving}, {high, "5", "1", hardFloor}, {high, "80", "1", surplus},
		{high, "37.8", "54", surplus}, {high, "37.79", "54", onPace}, {high, "37.81", "54", surplus},
	} {
		if got := posture(tc.week, good(tc.five, tc.clock), true, false, 0); got != tc.want {
			t.Error(tc, got)
		}
	}
	for _, stale := range []reading{reading{}, good("", "50"), good("90", ""), good("90", "-0.1"), good("80", "-1"), good("80", "0"), good("80", "100.1"), sample("90", "50", -time.Minute), sample("90", "50", 15*time.Minute+600*time.Millisecond), sample("80", "1", 16*time.Minute), {points: whole(90), clock: whole(50)}} {
		for _, prior := range []bool{true, false} {
			want := conserving
			if prior {
				want = hardFloor
			}
			if posture(stale, reading{}, false, prior, 0) != want || posture(high, stale, true, prior, 0) != want || posture(stale, reading{}, true, prior, 0) != want {
				t.Error(stale, prior)
			}
		}
	}
	for _, tc := range []struct {
		w, f  reading
		prior bool
		level int64
		want  string
	}{
		{sample("90", "50", 15*time.Minute), reading{}, false, 0, surplus},
		{sample("8", "50", 600*time.Minute), reading{}, false, 0, hardFloor},
		{sample("90", "50", 600*time.Minute), good("5", "1"), false, 0, hardFloor},
		{high, reading{}, false, -1, conserving}, {high, reading{}, true, -1, hardFloor},
		{high, reading{}, false, 1, hardFloor}, {reading{}, reading{}, false, 1, hardFloor},
		{high, good("80", "1"), true, 0, surplus}, {high, reading{}, false, 0, surplus},
	} {
		if got := posture(tc.w, tc.f, tc.f.points != nil, tc.prior, tc.level); got != tc.want {
			t.Error(tc, got)
		}
	}
}

func TestClaudePoolSequences(t *testing.T) {
	m := func(p, c string) member { return member{tier: "max", five: good(p, c), seenFive: true} }
	a, b := m("5", "50"), m("95", "50")
	seen, missing := member{tier: "max", seenFive: true}, member{tier: "max"}
	full, partial, gone := []member{a, b, b}, []member{a, seen, seen}, []member{seen, seen, seen}
	high := good("90", "50")
	if f, s := aggregate(full, true); !s || f.points.Cmp(whole(65)) != 0 || f.clock.Cmp(whole(50)) != 0 {
		t.Fatal(f)
	}
	if f, _ := aggregate([]member{m("50", "10"), m("50", "80"), m("50", "20")}, true); f.clock.Cmp(whole(80)) != 0 {
		t.Fatal(f)
	}
	for _, bad := range []member{{tier: "max", five: sample("95", "50", 16*time.Minute), seenFive: true}, m("95", "0"), m("95", "-1"), missing, {tier: "pro", seenFive: true}} {
		f, s := aggregate([]member{b, bad}, true)
		if posture(high, f, s, false, 0) != conserving || posture(high, f, s, true, 0) != hardFloor {
			t.Error(bad)
		}
	}
	for _, tc := range []struct {
		steps [][]member
		want  []string
	}{
		{[][]member{full, partial, gone, full}, []string{surplus, conserving, conserving, surplus}},
		{[][]member{full, {a, missing, missing}, full}, []string{surplus, conserving, surplus}},
		{[][]member{{a, a, a}, partial, {b, seen, seen}, gone, full}, []string{hardFloor, hardFloor, hardFloor, hardFloor, surplus}},
	} {
		prior := false
		for i, step := range tc.steps {
			f, s := aggregate(step, true)
			got := posture(high, f, s, prior, 0)
			if got != tc.want[i] {
				t.Error(i, got)
			}
			prior = got == hardFloor
		}
	}
	if _, s := aggregate([]member{missing, missing}, true); s {
		t.Fatal("never exposed")
	}
	if f, s := aggregate([]member{b, {tier: "pro"}}, true); posture(high, f, s, false, 0) != surplus {
		t.Fatal(f)
	}
	f, s := aggregate([]member{a, seen}, true)
	if !s || f.points != nil || f.clock != nil || posture(good("5", "50"), f, s, false, 0) != hardFloor || posture(high, f, s, false, 1) != hardFloor {
		t.Fatal("partial pool")
	}
}
