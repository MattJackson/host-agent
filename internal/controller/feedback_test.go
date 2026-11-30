package controller

import (
	"testing"
	"time"

	"github.com/pq/docker-server/host-agent/internal/sensors"
)

// A load burst must reach the curve within about one cycle. With the old
// symmetric 60s filter, raw 75 after a 15s step from 60 smoothed to ~63, so the
// curve stayed at MIN_FAN while the raw max raced to emergency (docker-1 sawtooth).
func TestCycle_HeatingReachesCurveWithinOneCycle(t *testing.T) {
	cfg := defaultCfg(t)
	reader := &stubReader{
		readings: []sensors.Reading{{CPUMax: 60}, {CPUMax: 75}},
		oks:      []bool{true, true},
	}
	c := newTestController(t, cfg, reader)
	clock := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return clock }
	stepCycle(c, &clock, 15*time.Second)
	stepCycle(c, &clock, 15*time.Second)
	if c.SmoothCPUTemp < 69 {
		t.Fatalf("smoothed CPU after 60→75 in 15s = %.1f, want >= 69 (fast attack)", c.SmoothCPUTemp)
	}
}

// Cooling keeps the slow filter: a 75→60 drop must not pull the curve input
// down in one cycle (that is what turns sensor jitter into fan pulses).
func TestCycle_CoolingStaysSlow(t *testing.T) {
	cfg := defaultCfg(t)
	reader := &stubReader{
		readings: []sensors.Reading{{CPUMax: 75}, {CPUMax: 60}},
		oks:      []bool{true, true},
	}
	c := newTestController(t, cfg, reader)
	clock := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return clock }
	stepCycle(c, &clock, 15*time.Second)
	stepCycle(c, &clock, 15*time.Second)
	if c.SmoothCPUTemp < 71 {
		t.Fatalf("smoothed CPU after 75→60 in 15s = %.1f, want >= 71 (slow release)", c.SmoothCPUTemp)
	}
}

// An emergency cycle must expose the peak to the learner's observer: the
// tripping class's last temp is the raw reading and its demand is MaxFan.
// Before v0.9.0 the emergency path returned first, the observer kept sampling
// the pre-trip value, and the learner never saw the class reach emergency.
func TestCycle_EmergencyRecordsPeakForLearner(t *testing.T) {
	cfg := defaultCfg(t)
	reader := &stubReader{
		readings: []sensors.Reading{{CPUMax: 60, HDDMax: 35}, {CPUMax: 85, HDDMax: 36}},
		oks:      []bool{true, true},
	}
	c := newTestController(t, cfg, reader)
	clock := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return clock }
	stepCycle(c, &clock, 15*time.Second)
	hddDemand := c.LastHDDDemand
	stepCycle(c, &clock, 15*time.Second)
	if !c.InEmergency {
		t.Fatal("want emergency")
	}
	if c.LastCPUTemp != 85 || c.LastCPUDemand != cfg.MaxFan {
		t.Errorf("cpu last temp/demand = %d/%d, want 85/%d", c.LastCPUTemp, c.LastCPUDemand, cfg.MaxFan)
	}
	// A class that did NOT trip keeps its own curve demand: feeding it the
	// chassis 100% would let its learner "reclaim" fan it never asked for.
	if c.LastHDDTemp != 36 || c.LastHDDDemand != hddDemand {
		t.Errorf("hdd last temp/demand = %d/%d, want 36/%d", c.LastHDDTemp, c.LastHDDDemand, hddDemand)
	}
}

// Trips count emergency ENTRIES per class, not cycles held in emergency, and
// TakeTrips drains them.
func TestCycle_TripsCountEntries(t *testing.T) {
	cfg := defaultCfg(t)
	reader := &stubReader{
		readings: []sensors.Reading{{CPUMax: 85}, {CPUMax: 86}, {CPUMax: 60}, {CPUMax: 82, SSDMax: 70}},
		oks:      []bool{true, true, true, true},
	}
	c := newTestController(t, cfg, reader)
	clock := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return clock }
	for i := 0; i < 4; i++ {
		stepCycle(c, &clock, 15*time.Second)
	}
	if got := c.TakeTrips(); got != [4]int{2, 0, 0, 1} {
		t.Fatalf("trips = %v, want [2 0 0 1]", got)
	}
	if got := c.TakeTrips(); got != [4]int{} {
		t.Fatalf("TakeTrips must reset, got %v", got)
	}
}
