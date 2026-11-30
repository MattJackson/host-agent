package learn

import "testing"

// cpuParams mirrors docker-1's CPU class in min-noise mode: emergency 80,
// target 75, span cap 70, safety floor 55 (target - 2*span).
func cpuParams() Params {
	p := DefaultParams(20, 70, 10)
	p.SafetyFloor = 55
	return p
}

// The docker-1 failure: comfort drifted to its cap, the bursty window never
// settles, and the CPU trips emergency every few minutes. A trip must lower the
// ramp-start even though TargetSeek alone would hold (not settled).
func TestSeek_TripLowersDespiteUnsettledWindow(t *testing.T) {
	o := Observation{SteadyTempC: 64, TempStdDev: 6.6, TempP90: 75, FanDemandP90: 19, EmergencyC: 80, TripsSinceLastTick: 1}
	if d := TargetSeek(o.SteadyTempC, o.TempStdDev, o.FanDemandP90, 70, 75, cpuParams()); d.Acted {
		t.Fatalf("precondition: TargetSeek alone holds on this window, got %+v", d)
	}
	d := Seek(o, 70, 75, cpuParams())
	if !d.Acted || d.Reason != ReasonEmergencyTrip || d.NewRampStart != 68 {
		t.Fatalf("trip must lower comfort 70→68, got %+v", d)
	}
}

// Peaks within SafetyHeadroomC of emergency add fan even with no trip.
func TestSeek_LowHeadroomLowers(t *testing.T) {
	o := Observation{SteadyTempC: 70, TempStdDev: 4, TempP90: 78, FanDemandP90: 40, EmergencyC: 80}
	d := Seek(o, 70, 75, cpuParams())
	if !d.Acted || d.Reason != ReasonLowHeadroom || d.NewRampStart != 69 {
		t.Fatalf("p90 78 vs emergency 80 must lower comfort by 1, got %+v", d)
	}
}

// The safety branches cannot walk the curve below SafetyFloor.
func TestSeek_SafetyFloor(t *testing.T) {
	o := Observation{SteadyTempC: 70, TempP90: 79, FanDemandP90: 40, EmergencyC: 80, TripsSinceLastTick: 3}
	if d := Seek(o, 56, 75, cpuParams()); d.NewRampStart != 55 {
		t.Fatalf("want floor 55, got %+v", d)
	}
	if d := Seek(o, 55, 75, cpuParams()); d.Acted || d.Reason != ReasonClamped {
		t.Fatalf("at floor must hold clamped, got %+v", d)
	}
}

// Saturated fan: low headroom cannot be fixed by the curve, so don't move it.
func TestSeek_LowHeadroomSaturatedHolds(t *testing.T) {
	o := Observation{SteadyTempC: 70, TempStdDev: 1, TempP90: 79, FanDemandP90: 100, EmergencyC: 80}
	if d := Seek(o, 65, 75, cpuParams()); d.Reason == ReasonLowHeadroom {
		t.Fatalf("saturated fan must not trigger low_headroom, got %+v", d)
	}
}

// Reclaim (raise ramp-start) is vetoed while peaks are near emergency or a trip
// is recent, and allowed once both are clear.
func TestSeek_ReclaimNeedsHeadroomAndCooldown(t *testing.T) {
	// Settled, p50 well under target, own demand above MIN_FAN → TargetSeek
	// would reclaim.
	base := Observation{SteadyTempC: 66, TempStdDev: 1, TempP90: 75, FanDemandP90: 30, EmergencyC: 80}
	p := cpuParams()
	if d := TargetSeek(base.SteadyTempC, base.TempStdDev, base.FanDemandP90, 62, 75, p); d.Reason != ReasonTooCool {
		t.Fatalf("precondition: TargetSeek reclaims, got %+v", d)
	}
	// ReclaimLine for emergency 80 / target 75 = max(74, 75) = 75: p90 76 vetoes.
	hot := base
	hot.TempP90 = 76
	if d := Seek(hot, 62, 75, p); d.Acted || d.Reason != ReasonNoHeadroom {
		t.Fatalf("p90 above reclaim line must veto, got %+v", d)
	}
	recent := base
	recent.RecentTrip = true
	if d := Seek(recent, 62, 75, p); d.Acted || d.Reason != ReasonNoHeadroom {
		t.Fatalf("recent trip must veto reclaim, got %+v", d)
	}
	if d := Seek(base, 62, 75, p); !d.Acted || d.Reason != ReasonTooCool || d.NewRampStart != 63 {
		t.Fatalf("clear headroom must reclaim 62→63, got %+v", d)
	}
}

// A hot-tolerant class whose target sits near emergency (passive GPU: target
// 87, emergency 90) may run at target: the safety line is target+hot tolerance,
// not emergency-3, so holding target does not add fan.
func TestSeek_SafetyLineRespectsTarget(t *testing.T) {
	p := DefaultParams(20, 82, 10)
	if got := SafetyLine(90, 87, p); got != 89 {
		t.Fatalf("SafetyLine(90,87) = %v, want 89", got)
	}
	if got := ReclaimLine(90, 87, p); got != 87 {
		t.Fatalf("ReclaimLine(90,87) = %v, want 87", got)
	}
	o := Observation{SteadyTempC: 87, TempStdDev: 0.5, TempP90: 88, FanDemandP90: 60, EmergencyC: 90}
	if d := Seek(o, 80, 87, p); d.Acted {
		t.Fatalf("GPU holding target must not move, got %+v", d)
	}
}

// Lines never cross: ReclaimLine < SafetyLine for every class envelope in use.
func TestSeek_LinesOrdered(t *testing.T) {
	p := DefaultParams(20, 70, 10)
	for _, c := range [][2]int{{80, 70}, {80, 75}, {80, 79}, {90, 87}, {90, 82}, {50, 40}, {50, 43}, {65, 50}, {65, 60}} {
		if r, s := ReclaimLine(c[0], c[1], p), SafetyLine(c[0], c[1], p); r >= s {
			t.Errorf("emergency %d target %d: reclaim %v >= safety %v", c[0], c[1], r, s)
		}
	}
}
