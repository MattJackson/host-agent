package main

import (
	"encoding/json"
	"os"
	"time"

	"github.com/pq/docker-server/host-agent/internal/adaptive"
	"github.com/pq/docker-server/host-agent/internal/config"
	"github.com/pq/docker-server/host-agent/internal/controller"
	"github.com/pq/docker-server/host-agent/internal/envelope"
	"github.com/pq/docker-server/host-agent/internal/learn"
)

// learnedStatePath persists the learned per-class curve comfort (ramp-start) so
// the agent resumes its converged operating point across restarts instead of
// re-learning from the profile default each boot.
const learnedStatePath = stateDir + "/learned.json"

// learnComfortFloor is the lowest the learner may push a comfort temperature.
// Below this the curve would ramp fans for a room-temperature class — pointless.
// The upper bound is per-class emergency - envelope.MinCurveSpan (comfortCap), so
// the curve's ramp is never narrower than the class's minimum span.
const learnComfortFloor = 20

// learnReclaimCooldown: after a class trips emergency, the learner will not raise
// its ramp-start (reclaim fan) for this long, so a quiet spell right after a hot
// burst cannot undo the correction the trip just forced (v0.9.0).
const learnReclaimCooldown = 24 * time.Hour

// learnEpoch is the learning-state schema/semantics version. BUMP IT whenever the
// learner's objective or curve placement changes in a way that makes previously
// persisted comfort values unsafe or meaningless to resume — on a mismatch
// loadBaseline DISCARDS the stale state and the box relearns from a clean scan.
// This is what lets a plain "push the new image" clean up the whole fleet: every
// box reads its old learned.json, sees the wrong epoch, drops it, and re-learns
// from the safe side. Routine releases that DON'T touch learning semantics keep
// the same epoch so hard-won learnings survive the upgrade.
//
// epoch 2 (v0.6.6): floor-guarded reclaim. Pre-epoch (epoch 0/absent) comforts
// were ratcheted up by the unguarded reclaim branch (docker-1 CPU→79) and MUST
// be discarded.
// epoch 3 (v0.6.7): per-class demand fed to the reclaim guard. epoch-2 comforts
// kept drifting on multi-class boxes — a class freeloaded another class's high
// chassis fan and ratcheted up anyway (docker-1 CPU 70→74 while the GPU held
// 78%). Those comforts are drifted and must be discarded.
// epoch 4 (v0.7.2): minimum curve span. The ramp-start ceiling moved from
// emergency-1 to emergency - MinCurveSpan (CPU 10°C). A comfort learned under
// the old ceiling can legitimately sit at emergency-4 — e.g. an idle CPU that
// holds its target at MIN_FAN pulls comfort up to target — leaving a 4°C ramp
// whose ~22%/°C gain turns sensor noise into fans pulsing through their whole
// range. Clamping such a value down would keep a placement made for a different
// curve shape, so epoch-3 state is discarded and the box re-scans.
const learnEpoch = 4

// comfortCap is the highest comfort (ramp-start) a class may use: emergency
// minus the class's minimum curve span.
func comfortCap(class envelope.Class, emergency int) int {
	return envelope.MaxRampStart(class, emergency)
}

// enforceCurveSpan clamps every class's configured/restored comfort down to its
// comfortCap and logs, once per class, when that cap sits below the mode TARGET
// (the target is within MinCurveSpan of emergency). That is expected for the
// hot-and-quiet modes against a tight emergency: the span still wins, so the
// curve starts adding fan a few degrees before target rather than hunting over
// a ramp only a few degrees wide. Called once at startup, after loadBaseline.
func enforceCurveSpan(cfg *config.Config, logger controller.Logger) {
	classes := []struct {
		name    string
		class   envelope.Class
		comfort *int
		target  int
		emerg   int
	}{
		{"cpu", envelope.CPU, &cfg.CPUComfort, cfg.CPUTarget, cfg.CPUEmergency},
		{"passive_gpu", envelope.PassiveGPU, &cfg.GPUComfort, cfg.GPUTarget, cfg.GPUEmergency},
		{"hdd", envelope.HDD, &cfg.HDDComfort, cfg.HDDTarget, cfg.HDDEmergency},
		{"ssd", envelope.SSD, &cfg.SSDComfort, cfg.SSDTarget, cfg.SSDEmergency},
	}
	for _, cl := range classes {
		hi := comfortCap(cl.class, cl.emerg)
		span := envelope.MinCurveSpan(cl.class)
		if *cl.comfort > hi {
			logger.Printf("curve span: %s comfort %d → %d (ramp must span ≥%d°C below emergency %d)", cl.name, *cl.comfort, hi, span, cl.emerg)
			*cl.comfort = hi
		}
		if cl.target > hi {
			logger.Printf("curve span: %s target %d is within %d°C of emergency %d — ramp-start capped at %d, so fan rises before target is reached", cl.name, cl.target, span, cl.emerg, hi)
		}
	}
}

type baseline struct {
	Epoch   int       `json:"epoch"`   // learnEpoch at save time; mismatch ⇒ discard + relearn
	Scanned bool      `json:"scanned"` // true once the first-run box scan has placed comfort
	SavedAt time.Time `json:"saved_at,omitempty"`
	CPU     int       `json:"cpu"`
	GPU     int       `json:"gpu"`
	HDD     int       `json:"hdd"`
	SSD     int       `json:"ssd"`
}

// loadBaseline overlays any persisted learned comfort onto cfg (clamped to the
// safe envelope) and reports whether this box has already been scanned. No-op /
// returns false on first run (file absent) — cfg keeps its profile comfort and
// the caller runs the box scan.
func loadBaseline(path string, cfg *config.Config, logger controller.Logger) (scanned bool, savedAt time.Time) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, time.Time{}
	}
	var bl baseline
	if err := json.Unmarshal(b, &bl); err != nil {
		logger.Printf("learn: ignoring unreadable %s: %v", path, err)
		return false, time.Time{}
	}
	// Schema-epoch gate: stale-semantics state is discarded, not resumed. This is
	// the fleet-wide auto-cleanup — an old (pre-floor-guard) learned.json would
	// otherwise reload the drifted comforts that pinned fans low on a hot plant.
	if bl.Epoch != learnEpoch {
		logger.Printf("learn: discarding stale learned state (epoch %d != %d) — relearning from scan; %s", bl.Epoch, learnEpoch, path)
		_ = os.Remove(path)
		return false, time.Time{}
	}
	// A restored comfort above the span cap is clamped DOWN to it (not ignored):
	// the persisted value still says "this class runs cool enough to ramp late",
	// and the cap is the latest it may ramp. Below the floor stays ignored.
	apply := func(name string, v int, dst *int, hi int) {
		if v < learnComfortFloor {
			return
		}
		if v > hi {
			logger.Printf("learn: restored %s comfort %d above span cap — clamped to %d", name, v, hi)
			v = hi
		}
		*dst = v
	}
	apply("cpu", bl.CPU, &cfg.CPUComfort, comfortCap(envelope.CPU, cfg.CPUEmergency))
	apply("passive_gpu", bl.GPU, &cfg.GPUComfort, comfortCap(envelope.PassiveGPU, cfg.GPUEmergency))
	apply("hdd", bl.HDD, &cfg.HDDComfort, comfortCap(envelope.HDD, cfg.HDDEmergency))
	apply("ssd", bl.SSD, &cfg.SSDComfort, comfortCap(envelope.SSD, cfg.SSDEmergency))
	logger.Printf("learn: restored baseline scanned=%v comfort cpu=%d gpu=%d hdd=%d ssd=%d (from %s)",
		bl.Scanned, cfg.CPUComfort, cfg.GPUComfort, cfg.HDDComfort, cfg.SSDComfort, path)
	return bl.Scanned, bl.SavedAt
}

// saveBaseline atomically persists the current comfort + scanned flag.
func saveBaseline(path string, cfg *config.Config, scanned bool) error {
	b, err := json.Marshal(baseline{
		Epoch:   learnEpoch,
		Scanned: scanned,
		SavedAt: time.Now().UTC(),
		CPU:     cfg.CPUComfort, GPU: cfg.GPUComfort, HDD: cfg.HDDComfort, SSD: cfg.SSDComfort,
	})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// runLearnTick runs the target-seeking learner once over every class, nudging
// each class's curve comfort toward holding steady-state == its TARGET at the
// minimum fan that maintains it. Returns true if any comfort changed.
//
// Runs in the SAME goroutine as the control cycle (called from the main loop on
// a slow cadence), so writing cfg.*Comfort here races nothing — the controller
// reads cfg in the same goroutine's next runCycle.
// trips is the per-class emergency-entry count since the previous tick
// (Controller.TakeTrips); lastTrip carries each class's most recent trip time
// across ticks for the reclaim cooldown (in-memory: a restart forgets it, but the
// window p90 reclaim veto still applies).
func runLearnTick(cfg *config.Config, obs *adaptive.Observer, trips [4]int, lastTrip *[4]time.Time, now time.Time, logger controller.Logger) bool {
	type cls struct {
		name    string
		class   envelope.Class
		comfort *int
		target  int
		emerg   int
	}
	classes := []cls{
		{"cpu", envelope.CPU, &cfg.CPUComfort, cfg.CPUTarget, cfg.CPUEmergency},
		{"passive_gpu", envelope.PassiveGPU, &cfg.GPUComfort, cfg.GPUTarget, cfg.GPUEmergency},
		{"hdd", envelope.HDD, &cfg.HDDComfort, cfg.HDDTarget, cfg.HDDEmergency},
		{"ssd", envelope.SSD, &cfg.SSDComfort, cfg.SSDTarget, cfg.SSDEmergency},
	}
	changed := false
	for i, cl := range classes {
		if trips[i] > 0 {
			lastTrip[i] = now
		}
		hi := comfortCap(cl.class, cl.emerg)
		if cl.target <= 0 || hi < learnComfortFloor {
			continue
		}
		st := obs.Stats(cl.class)
		if st.TempP50 <= 0 {
			continue // class absent or no data yet
		}
		p := learn.DefaultParams(learnComfortFloor, hi, float64(cfg.MinFan))
		p.SafetyFloor = max(learnComfortFloor, min(hi, cl.target-2*envelope.MinCurveSpan(cl.class)))
		d := learn.Seek(learn.Observation{
			SteadyTempC:        st.TempP50,
			TempStdDev:         st.TempStdDev,
			TempP90:            st.TempP90,
			FanDemandP90:       st.FanDemandP90,
			EmergencyC:         cl.emerg,
			TripsSinceLastTick: trips[i],
			RecentTrip:         !lastTrip[i].IsZero() && now.Sub(lastTrip[i]) < learnReclaimCooldown,
		}, *cl.comfort, cl.target, p)
		if d.Acted {
			logger.Printf("learn[%s]: steady=%.1f p90=%.1f target=%d emergency=%d trips=%d stddev=%.2f fanP90=%.0f → %s, comfort %d→%d",
				cl.name, st.TempP50, st.TempP90, cl.target, cl.emerg, trips[i], st.TempStdDev, st.FanDemandP90, d.Reason, *cl.comfort, d.NewRampStart)
			*cl.comfort = d.NewRampStart
			changed = true
		}
	}
	return changed
}
