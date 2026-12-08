package engine

import (
	"testing"

	kitmetrics "github.com/anatolykoptev/go-kit/metrics"
)

// TestWarmAlertBoundedMetrics_PreRegistersFullMatrix swaps the package
// registry for a fresh in-memory one (no prom bridge → no DefaultRegisterer
// collision) and asserts that warmAlertBoundedMetrics seeds every
// platform×outcome key backing GojobSourceParseFail / GojobSourceNoKey, plus
// every discovery-source key backing GojobDelegationFallback (see
// ~/deploy/server-config/config/prometheus/alerts-go-job.yml).
//
// Presence, not just value, is what's asserted: a MISSING key is exactly the
// bug this warm-up fixes (increase() cannot see a series' first real
// increment when the series doesn't exist yet); value 0 on a PRESENT key is
// the correct warmed state. Revert warmAlertBoundedMetrics to a no-op and
// every assertion below goes red — the map lookup on the fresh registry
// returns "not found", not a zero.
func TestWarmAlertBoundedMetrics_PreRegistersFullMatrix(t *testing.T) {
	orig := reg
	t.Cleanup(func() { reg = orig })
	reg = kitmetrics.NewRegistry()

	warmAlertBoundedMetrics()

	snap := reg.Snapshot()

	for p := range validPlatforms {
		for oc := range validPlatformOutcomes {
			key := MetricPlatformResults + "{platform=" + p + ",outcome=" + oc + "}"
			if v, ok := snap[key]; !ok || v != 0 {
				t.Errorf("platform_results_total series %q missing/non-zero after warm-up (present=%v value=%d)", key, ok, v)
			}
		}
	}

	// The two alert-critical outcomes explicitly, matching alerts-go-job.yml
	// (GojobSourceParseFail / GojobSourceNoKey fire on any platform).
	for _, key := range []string{
		MetricPlatformResults + "{platform=greenhouse,outcome=" + outcomeParseFail + "}",
		MetricPlatformResults + "{platform=greenhouse,outcome=" + outcomeNoKey + "}",
	} {
		if _, ok := snap[key]; !ok {
			t.Errorf("alert-backing series %q not pre-registered", key)
		}
	}

	for src := range validDiscoverySources {
		key := MetricHuntDiscoverySource + "{source=" + src + "}"
		if v, ok := snap[key]; !ok || v != 0 {
			t.Errorf("hunt_discovery_source_total series %q missing/non-zero after warm-up (present=%v value=%d)", key, ok, v)
		}
	}

	// job_search_extraction_total{outcome} — the Prometheus increase() surface
	// for the unparseable counter this PR adds. The warm-up feeds the Prom
	// bridge; FormatMetrics (asserted separately) is a different oracle. A
	// missing series here means increase() cannot see the first unparseable
	// event after a restart — the same gap that already cost this repo a
	// counter that incremented and never appeared. Iterate the SAME map the
	// warm-up loop uses so a future outcome (e.g. "truncated" from #428) is
	// asserted automatically.
	// Mutation: delete the `for oc := range validJobSearchExtractionOutcomes`
	// loop in warmAlertBoundedMetrics → every key below goes missing → RED.
	for oc := range validJobSearchExtractionOutcomes {
		key := MetricJobSearchExtraction + "{outcome=" + oc + "}"
		if v, ok := snap[key]; !ok || v != 0 {
			t.Errorf("job_search_extraction_total series %q missing/non-zero after warm-up (present=%v value=%d) — warmAlertBoundedMetrics does not pre-register the extraction outcome matrix", key, ok, v)
		}
	}
}

// TestWarmAlertBoundedMetrics_PreRegistersHuntScoringCounters asserts that
// warmAlertBoundedMetrics seeds every bounded hunt-scoring counter series that
// the degradation and skipped-budget alert triage queries consume. Presence,
// not just value, is what's asserted: a missing key is exactly the first-event
// invisibility gap (increase() cannot diff a series that did not exist before
// its first real increment). The assertions iterate the same bounded maps the
// warm-up loops and incrementers use so a future bounded value is covered
// automatically, never hand-listed here.
//
// Mutation: removing the two new loops from warmAlertBoundedMetrics makes this fail by assertion.
func TestWarmAlertBoundedMetrics_PreRegistersHuntScoringCounters(t *testing.T) {
	orig := reg
	t.Cleanup(func() { reg = orig })
	reg = kitmetrics.NewRegistry()

	warmAlertBoundedMetrics()

	snap := reg.Snapshot()

	for reason := range validHuntScoringDegradedReasons {
		key := MetricHuntScoringDegradedReason + "{reason=" + reason + "}"
		if v, ok := snap[key]; !ok || v != 0 {
			t.Errorf("hunt_scoring_degraded_total series %q missing/non-zero after warm-up (present=%v value=%d)", key, ok, v)
		}
	}
	for result := range validHuntScoreLLMResults {
		key := MetricHuntScoreLLM + "{result=" + result + "}"
		if v, ok := snap[key]; !ok || v != 0 {
			t.Errorf("hunt_score_llm_total series %q missing/non-zero after warm-up (present=%v value=%d)", key, ok, v)
		}
	}

	IncrHuntScoringDegradedReason("breaker_open")
	snap = reg.Snapshot()
	key := MetricHuntScoringDegradedReason + "{reason=breaker_open}"
	if v := snap[key]; v != 1 {
		t.Errorf("increment after warm-up landed on a twin/missing series %q (value=%d, want 1)", key, v)
	}
}

// TestInit_WarmsPlatformResultsMatrix is an integration-level check that
// Init() itself performs the warm-up (not just that the helper works in
// isolation). It drives the real Init() path and inspects the resulting
// registry's local Snapshot — which only contains the labeled key if Init()
// actually invoked warmAlertBoundedMetrics before returning.
func TestInit_WarmsPlatformResultsMatrix(t *testing.T) {
	Init(Config{})

	snap := reg.Snapshot()
	key := MetricPlatformResults + "{platform=linkedin,outcome=" + outcomeParseFail + "}"
	if v, ok := snap[key]; !ok || v != 0 {
		t.Errorf("Init() did not warm %q (present=%v value=%d) — warmAlertBoundedMetrics not wired into Init", key, ok, v)
	}
}

// TestWarmAlertBoundedMetrics_PreRegistersESC2Gauges verifies that the three
// ESC-2 scoring-degradation gauges are pre-registered at 0 by
// warmAlertBoundedMetrics, so equality-based alerts
// (gojob_hunt_scoring_degraded == 1) have a Prometheus series to evaluate
// before the first real event.
//
// Without this pre-registration, SetHuntScoringDegraded's early-return on
// prev==degraded (always true on the first cycle_reset call, since
// scoringDegradedState initializes false) leaves the gauge absent from
// Prometheus until a real 0→1 transition — the alert sees "no data", not 0.
//
// P3: the unscored-jobs gauges carry the {account} label — the account set is
// dynamic (enumerated per cycle), so they are created on first Set and must
// NOT be pre-registered as unlabelled series.
//
// RED-on-revert: remove the reg.Gauge(MetricHuntScoringDegraded).Set(0) line
// from warmAlertBoundedMetrics → the key goes missing → RED.
func TestWarmAlertBoundedMetrics_PreRegistersESC2Gauges(t *testing.T) {
	orig := reg
	t.Cleanup(func() { reg = orig })
	reg = kitmetrics.NewRegistry()

	warmAlertBoundedMetrics()

	snap := reg.GaugeSnapshot()
	if v, ok := snap[MetricHuntScoringDegraded]; !ok || v != 0 {
		t.Errorf("ESC-2 gauge %q missing/non-zero after warm-up (present=%v value=%v) — warmAlertBoundedMetrics does not pre-register it", MetricHuntScoringDegraded, ok, v)
	}
	for _, name := range []string{
		MetricHuntUnscoredJobsCount,
		MetricHuntUnscoredJobsMaxAge,
	} {
		if _, ok := snap[name]; ok {
			t.Errorf("unscored gauge %q must NOT be pre-registered unlabelled — P3 series carry {account} and are created on first Set", name)
		}
	}
}
