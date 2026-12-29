package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anatolykoptev/go_job/internal/engine"
)

// opportunity_sources_test.go: Falsification tests for the scheduled ingest
// source observability metrics. Each test breaks the thing it guards — a compile
// error is NOT a falsification; the binary must run and the assertion must fail.
//
// F1 — freshness gauge — per-source: make one source return zero rows → its
//   gauge must stop advancing while others advance.
// F2 — outcome discrimination — fetch_error vs parse_error: make a source fail
//   at fetch, then separately at parse → the counter must land on the right label.
// F3 — derived source list — add a source to the real fan-out WITHOUT touching
//   any metric registration → the pre-touch/seed must pick it up automatically.

// --- F1: freshness gauge is per-source, not blanket ---

// TestF1_FreshnessGauge_PerSource verifies that the freshness gauge
// (gojob_hunt_source_last_success_timestamp) advances ONLY for sources that
// yield at least one row. A source returning zero rows must NOT advance.
//
// Revert-red (mutation 1): remove the `if len(bounties) > 0` guard before
//
//	SetHuntSourceLastSuccess → opire's gauge also advances → assert opire==0 RED.
//
// Revert-red (mutation 2): remove SetHuntSourceLastSuccess entirely → bountyhub's
//
//	gauge stays at 0 → assert bountyhub>0 RED.
func TestF1_FreshnessGauge_PerSource(t *testing.T) {
	engine.InitTestRegistry()

	origBounty := bountyFetchSources
	t.Cleanup(func() { bountyFetchSources = origBounty })

	bountyFetchSources = []struct {
		name string
		fn   func(ctx context.Context, limit int) ([]engine.BountyListing, error)
	}{
		{"bountyhub", func(_ context.Context, _ int) ([]engine.BountyListing, error) {
			return []engine.BountyListing{{Title: "test-bounty"}}, nil // yields rows
		}},
		{"opire", func(_ context.Context, _ int) ([]engine.BountyListing, error) {
			return nil, nil // yields zero rows
		}},
	}

	items, summary := fetchAllBountiesImpl(context.Background(), 10, false)

	bountyhubGauge := engine.GetGaugeValue("hunt_source_last_success_timestamp{kind=bounty,source=bountyhub}")
	opireGauge := engine.GetGaugeValue("hunt_source_last_success_timestamp{kind=bounty,source=opire}")

	if bountyhubGauge <= 0 {
		t.Errorf("F1 FAIL: bountyhub yielded %d rows → freshness gauge must advance (>0), got %v", len(items), bountyhubGauge)
	}
	if opireGauge != 0 {
		t.Errorf("F1 FAIL: opire yielded 0 rows → freshness gauge must NOT advance (==0), got %v", opireGauge)
	}
	if summary["bountyhub"] != 1 {
		t.Errorf("F1 FAIL: summary[bountyhub] = %d, want 1", summary["bountyhub"])
	}
	if summary["opire"] != 0 {
		t.Errorf("F1 FAIL: summary[opire] = %d, want 0", summary["opire"])
	}
}

// --- F2: outcome discrimination — fetch_error vs parse_error ---

// TestF2_OutcomeDiscrimination_FetchVsParse verifies that a non-ErrParse error
// lands on outcome=fetch_error and an ErrParse-wrapped error lands on
// outcome=parse_error — the distinction that would have pointed at the right
// layer for the hackerone truncated-read failure (reported as parse but actually
// a fetch-level truncation).
//
// Revert-red (mutation): make classifySourceOutcome return "fetch_error" for all
//
//	errors → parse_error assertion RED.
//
// Revert-red (mutation 2): make classifySourceOutcome return "parse_error" for all
//
//	errors → fetch_error assertion RED.
func TestF2_OutcomeDiscrimination_FetchVsParse(t *testing.T) {
	engine.InitTestRegistry()

	origBounty := bountyFetchSources
	t.Cleanup(func() { bountyFetchSources = origBounty })

	fetchErr := errors.New("network timeout")
	parseErr := fmt.Errorf("decode failed: %w", ErrParse)

	bountyFetchSources = []struct {
		name string
		fn   func(ctx context.Context, limit int) ([]engine.BountyListing, error)
	}{
		{"bountyhub", func(_ context.Context, _ int) ([]engine.BountyListing, error) {
			return nil, fetchErr
		}},
		{"opire", func(_ context.Context, _ int) ([]engine.BountyListing, error) {
			return nil, parseErr
		}},
	}

	fetchAllBountiesImpl(context.Background(), 10, false)

	snap := engine.GetMetrics()

	fetchKey := "hunt_source_outcome_total{kind=bounty,source=bountyhub,outcome=fetch_error}"
	parseKey := "hunt_source_outcome_total{kind=bounty,source=opire,outcome=parse_error}"

	if snap[fetchKey] != 1 {
		t.Errorf("F2 FAIL: bountyhub returned a non-ErrParse error → outcome must be fetch_error (count=1), got %d", snap[fetchKey])
	}
	if snap[parseKey] != 1 {
		t.Errorf("F2 FAIL: opire returned an ErrParse-wrapped error → outcome must be parse_error (count=1), got %d", snap[parseKey])
	}
	// Cross-check: the wrong outcomes must NOT have fired.
	if snap["hunt_source_outcome_total{kind=bounty,source=bountyhub,outcome=parse_error}"] != 0 {
		t.Errorf("F2 FAIL: bountyhub must NOT land on parse_error")
	}
	if snap["hunt_source_outcome_total{kind=bounty,source=opire,outcome=fetch_error}"] != 0 {
		t.Errorf("F2 FAIL: opire must NOT land on fetch_error")
	}
}

// --- F3: derived source list — auto-picks-up new source ---

// TestF3_DerivedSourceList_AutoPicksUpNewSource verifies that adding a source to
// the real fan-out table (bountyFetchSources) WITHOUT touching any metric
// registration causes the pre-touch (warmAlertBoundedMetrics) to automatically
// seed the new source's series. This is the difference between instrumentation
// that stays true and instrumentation that rots the first time someone adds a
// source.
//
// The test simulates the real derivation path:
//  1. Add a source to bountyFetchSources (the real fan-out table).
//  2. Re-derive BountySourceNames() from the table → must include the new source.
//  3. Re-register with engine.RegisterHuntSources (as init() does).
//  4. Call engine.Init() → warmAlertBoundedMetrics pre-touches the new source.
//  5. Assert the new source's series exist in the registry snapshot.
//
// Revert-red (mutation): if BountySourceNames() read from a hand-maintained list
//
//	instead of ranging bountyFetchSources → the new source is missing from the
//	derived list → not registered → not pre-touched → assertion RED.
func TestF3_DerivedSourceList_AutoPicksUpNewSource(t *testing.T) {
	// Save original state for cleanup.
	origBounty := bountyFetchSources
	origBountyNames := BountySourceNames()
	t.Cleanup(func() {
		bountyFetchSources = origBounty
		engine.RegisterHuntSources(map[string][]string{
			"security":  SecuritySourceNames(),
			"bounty":    origBountyNames,
			"freelance": FreelanceSourceNames(),
		})
	})

	// Step 1: add a new source to the real fan-out table — NO metric registration touched.
	bountyFetchSources = append(bountyFetchSources, struct {
		name string
		fn   func(ctx context.Context, limit int) ([]engine.BountyListing, error)
	}{
		"newtestsource", func(_ context.Context, _ int) ([]engine.BountyListing, error) {
			return nil, nil
		},
	})

	// Step 2: re-derive source names from the updated table.
	names := BountySourceNames()
	found := false
	for _, n := range names {
		if n == "newtestsource" {
			found = true
		}
	}
	if !found {
		t.Fatal("F3 FAIL: BountySourceNames() must include 'newtestsource' added to bountyFetchSources — if this fails, the source list is hand-maintained, not derived from the real fan-out")
	}

	// Step 3: re-register with the updated list (simulates what init() does).
	engine.RegisterHuntSources(map[string][]string{
		"security":  SecuritySourceNames(),
		"bounty":    names,
		"freelance": FreelanceSourceNames(),
	})

	// Step 4: engine.Init creates a fresh registry and calls warmAlertBoundedMetrics,
	// which reads registeredHuntSources and pre-touches every known source.
	// Save/restore Cfg fields that TestMain set up (HTTPClient, FetchTimeout) —
	// engine.Init replaces Cfg with the passed Config{}, which would leave
	// subsequent sherlock/ats tests with a nil HTTP client and 0 timeout.
	origHTTPClient := engine.Cfg.HTTPClient
	origFetchTimeout := engine.Cfg.FetchTimeout
	engine.Init(engine.Config{})
	engine.Cfg.HTTPClient = origHTTPClient
	engine.Cfg.FetchTimeout = origFetchTimeout

	// Step 5: the new source's series must be pre-touched (exist at 0).
	snap := engine.GetMetrics()
	outcomeKey := "hunt_source_outcome_total{kind=bounty,source=newtestsource,outcome=ok}"
	v, ok := snap[outcomeKey]
	if !ok {
		t.Errorf("F3 FAIL: new source 'newtestsource' outcome counter not pre-touched by warmAlertBoundedMetrics — series must exist")
	}
	if v != 0 {
		t.Errorf("F3 FAIL: pre-touched series must be 0, got %d", v)
	}

	// Also check the freshness gauge was pre-touched at 0.
	gaugeVal := engine.GetGaugeValue("hunt_source_last_success_timestamp{kind=bounty,source=newtestsource}")
	if gaugeVal != 0 {
		t.Errorf("F3 FAIL: new source freshness gauge must be pre-touched at 0, got %v", gaugeVal)
	}
}

// TestF3_SourceNames_Complete verifies that the derived source name lists match
// the real fan-out tables exactly — no hand-maintained list can drift.
func TestF3_SourceNames_Complete(t *testing.T) {
	// Bounty: 6 sources (bountyhub + opire + bountyhub + boss + lightning + collaborators)
	bn := BountySourceNames()
	if len(bn) != len(bountyFetchSources) {
		t.Errorf("BountySourceNames len=%d != bountyFetchSources len=%d — list is not derived from the table", len(bn), len(bountyFetchSources))
	}

	// Security: 5 BTD + 4 non-BTD = 9 sources
	sn := SecuritySourceNames()
	expectedSec := len(securitySources) + len(securityFetchSources)
	if len(sn) != expectedSec {
		t.Errorf("SecuritySourceNames len=%d != securitySources(%d) + securityFetchSources(%d) = %d — list is not derived from the tables", len(sn), len(securitySources), len(securityFetchSources), expectedSec)
	}

	// Freelance: 2 sources
	fn := FreelanceSourceNames()
	if len(fn) != len(freelanceFetchSources) {
		t.Errorf("FreelanceSourceNames len=%d != freelanceFetchSources len=%d — list is not derived from the table", len(fn), len(freelanceFetchSources))
	}
}

// --- P1: per-source panic isolation inside a kind's fan-out (#378) ---

// TestP1_PanicIsolation_BountyAndFreelance verifies that a panic inside one
// source fn costs only that source: the panic does not escape
// fetchAll*Impl, the source AFTER the panicking one still runs and its rows
// are returned (so the kind's Persist* call still receives them), summary
// holds both names (the panicking source at 0), the panicking source bumps
// outcome=panic and the ok source bumps outcome=ok. Same shape for the
// freelance fan-out.
//
// The source names are real registered ones (opire/bountyhub, remoteok/
// himalayas) because IncrHuntSourceOutcome drops unregistered sources (the
// cardinality guard); the fns themselves are replaced.
//
// Mutation: remove the panic outcome increment in callSourceGuarded to make
// the panic counter assertion fail. Inverting the if panicked branch in
// fetchAllBountiesImpl or fetchAllFreelanceImpl also fails these assertions.
func TestP1_PanicIsolation_BountyAndFreelance(t *testing.T) {
	engine.InitTestRegistry()

	origBounty := bountyFetchSources
	origFreelance := freelanceFetchSources
	t.Cleanup(func() {
		bountyFetchSources = origBounty
		freelanceFetchSources = origFreelance
	})

	// Bounty: panicking source FIRST, then an ok source. Without per-source
	// containment the panic aborts the loop before bountyhub runs.
	bountyFetchSources = []struct {
		name string
		fn   func(ctx context.Context, limit int) ([]engine.BountyListing, error)
	}{
		{"opire", func(_ context.Context, _ int) ([]engine.BountyListing, error) {
			panic("malformed bounty response")
		}},
		{"bountyhub", func(_ context.Context, _ int) ([]engine.BountyListing, error) {
			return []engine.BountyListing{{Title: "ok-bounty"}}, nil
		}},
	}

	var (
		bounties []engine.BountyListing
		bSummary SourceSummary
	)
	assert.NotPanics(t, func() {
		bounties, bSummary = fetchAllBountiesImpl(context.Background(), 10, false)
	})

	require.Len(t, bounties, 1, "the ok source's rows must reach the caller so Persist* still sees them")
	assert.Equal(t, "ok-bounty", bounties[0].Title)
	assert.Contains(t, bSummary, "opire", "summary must hold the panicking source")
	assert.Contains(t, bSummary, "bountyhub", "summary must hold the ok source")
	assert.Equal(t, 0, bSummary["opire"])
	assert.Equal(t, 1, bSummary["bountyhub"])

	snap := engine.GetMetrics()
	assert.Equal(t, int64(1), snap["hunt_source_outcome_total{kind=bounty,source=opire,outcome="+engine.SourceOutcomePanic+"}"],
		"panicking source must bump outcome=panic")
	assert.Equal(t, int64(1), snap["hunt_source_outcome_total{kind=bounty,source=bountyhub,outcome=ok}"],
		"ok source must bump outcome=ok")
	assert.Equal(t, int64(0), snap["hunt_source_outcome_total{kind=bounty,source=opire,outcome=fetch_error}"],
		"a panic must NOT be laundered into fetch_error")

	// Freelance: same shape — remoteok panics, himalayas must still run.
	freelanceFetchSources = []struct {
		name string
		fn   func(ctx context.Context, limit int) ([]engine.FreelanceJob, error)
	}{
		{"remoteok", func(_ context.Context, _ int) ([]engine.FreelanceJob, error) {
			panic("malformed freelance response")
		}},
		{"himalayas", func(_ context.Context, _ int) ([]engine.FreelanceJob, error) {
			return []engine.FreelanceJob{{Title: "ok-job"}}, nil
		}},
	}

	var (
		fJobs    []engine.FreelanceJob
		fSummary SourceSummary
	)
	assert.NotPanics(t, func() {
		fJobs, fSummary = fetchAllFreelanceImpl(context.Background(), 10, false)
	})

	require.Len(t, fJobs, 1, "the ok source's rows must reach the caller so Persist* still sees them")
	assert.Equal(t, "ok-job", fJobs[0].Title)
	assert.Contains(t, fSummary, "remoteok")
	assert.Contains(t, fSummary, "himalayas")
	assert.Equal(t, 0, fSummary["remoteok"])
	assert.Equal(t, 1, fSummary["himalayas"])

	snap = engine.GetMetrics()
	assert.Equal(t, int64(1), snap["hunt_source_outcome_total{kind=freelance,source=remoteok,outcome="+engine.SourceOutcomePanic+"}"],
		"panicking source must bump outcome=panic")
	assert.Equal(t, int64(1), snap["hunt_source_outcome_total{kind=freelance,source=himalayas,outcome=ok}"],
		"ok source must bump outcome=ok")
}

// Mutation: invert the if panicked branch in fetchAllSecurityImpl or remove
// the panic outcome increment in callSourceGuarded.
func TestSecurityPanicIsolation_NonBTD(t *testing.T) {
	engine.InitTestRegistry()

	originalBTD, originalNonBTD := securitySources, securityFetchSources
	t.Cleanup(func() {
		securitySources, securityFetchSources = originalBTD, originalNonBTD
	})
	securitySources = nil
	sources := slices.Clone(originalNonBTD[:2])
	sources[0].fn = func(context.Context, int) ([]engine.SecurityProgram, error) {
		panic("malformed security response")
	}
	healthy := []engine.SecurityProgram{{Name: "healthy non-BTD program"}}
	sources[1].fn = func(context.Context, int) ([]engine.SecurityProgram, error) {
		return healthy, nil
	}
	securityFetchSources = sources

	rows, summary := fetchAllSecurityImpl(context.Background(), 10, false)
	require.Equal(t, healthy, rows)
	assert.Equal(t, SourceSummary{"btd": 0, sources[0].name: 0, sources[1].name: 1}, summary)
	metrics := engine.GetMetrics()
	assert.Equal(t, int64(1), metrics["hunt_source_outcome_total{kind=security,source="+sources[0].name+",outcome="+engine.SourceOutcomePanic+"}"])
	assert.Equal(t, int64(0), metrics["hunt_source_outcome_total{kind=security,source="+sources[0].name+",outcome=fetch_error}"])
}

// Mutation: invert the if panicked branch in fetchAllSecurityPrograms,
// remove its lastErr assignment, or remove the increment in callSourceGuarded.
func TestSecurityPanicIsolation_BTD(t *testing.T) {
	engine.InitTestRegistry()

	originalSources, originalClient := securitySources, engine.Cfg.HTTPClient
	t.Cleanup(func() {
		securitySources, engine.Cfg.HTTPClient = originalSources, originalClient
	})
	engine.Cfg.HTTPClient = &http.Client{Transport: securityPanicTestTransport{}}
	sources := slices.Clone(originalSources[:2])
	sources[0].parser = func([]byte) ([]engine.SecurityProgram, error) {
		panic("malformed BTD response")
	}
	healthy := []engine.SecurityProgram{{Name: "healthy BTD program"}}
	sources[1].parser = func([]byte) ([]engine.SecurityProgram, error) {
		return healthy, nil
	}
	securitySources = sources

	rows, cacheable, err := fetchAllSecurityPrograms(context.Background())
	require.NoError(t, err)
	assert.False(t, cacheable)
	require.Equal(t, healthy, rows)
	metrics := engine.GetMetrics()
	assert.Equal(t, int64(1), metrics["hunt_source_outcome_total{kind=security,source="+sources[0].platform+",outcome="+engine.SourceOutcomePanic+"}"])
	assert.Equal(t, int64(0), metrics["hunt_source_outcome_total{kind=security,source="+sources[0].platform+",outcome=parse_error}"])

	securitySources = sources[:1]
	rows, cacheable, err = fetchAllSecurityPrograms(context.Background())
	assert.False(t, cacheable)
	require.EqualError(t, err, "security: all sources failed: source "+sources[0].platform+" panicked: malformed BTD response")
	assert.Empty(t, rows)
}

// Exercise on-demand reads all the way through the in-memory cache. A recovered
// source must be visible on the next request, with no wait for the TTL.
func TestRecoveredSourceCache(t *testing.T) {
	engine.InitTestRegistry()
	originalSources, originalClient := securitySources, engine.Cfg.HTTPClient
	originalNonBTD := securityFetchSources
	t.Cleanup(func() {
		securitySources, engine.Cfg.HTTPClient = originalSources, originalClient
		securityFetchSources = originalNonBTD
		engine.InitCache("", engine.CacheTTL, 100, 0)
	})
	engine.InitCache("", engine.CacheTTL, 100, 0)
	engine.Cfg.HTTPClient = &http.Client{Transport: securityPanicTestTransport{}}
	securitySources = slices.Clone(originalSources[:2])
	attempts := 0
	securitySources[0].parser = func([]byte) ([]engine.SecurityProgram, error) {
		attempts++
		if attempts == 1 {
			panic("sample parse failure")
		}
		return []engine.SecurityProgram{{Name: "recovered"}}, nil
	}
	securitySources[1].parser = func([]byte) ([]engine.SecurityProgram, error) {
		return []engine.SecurityProgram{{Name: "steady"}}, nil
	}

	ctx := context.Background()
	complete := []engine.SecurityProgram{{Name: "recovered"}, {Name: "steady"}}
	for i, want := range [][]engine.SecurityProgram{
		{{Name: "steady"}},
		complete,
		complete,
	} {
		rows, err := SearchSecurityPrograms(ctx, 10)
		require.NoError(t, err)
		require.Equal(t, want, rows, "request %d", i+1)
	}
	require.Equal(t, 2, attempts, "the complete response must be cached")

	// Scheduled ingestion reads the live source without replacing the on-demand cache.
	securityFetchSources = nil
	securitySources[1].parser = func([]byte) ([]engine.SecurityProgram, error) {
		return []engine.SecurityProgram{{Name: "updated"}}, nil
	}
	live, summary := fetchAllSecurityImpl(ctx, 1, false)
	require.Equal(t, []engine.SecurityProgram{{Name: "recovered"}, {Name: "updated"}}, live)
	require.Equal(t, SourceSummary{"btd": 2}, summary)
	cached, err := SearchSecurityPrograms(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, complete, cached)
	require.Equal(t, 3, attempts)
}

type securityPanicTestTransport struct{}

func (securityPanicTestTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("[]"))}, nil
}

// --- P2: pre-touch covers the panic outcome for every registered source (#378) ---

// TestP2_Pretouch_PanicOutcome_AllSources verifies that after engine.Init
// (warmAlertBoundedMetrics) every source in the registered hunt-source
// registry has hunt_source_outcome_total{...,outcome=panic} present at 0 —
// so a panic that has never fired is a visible 0-series, not a missing one.
// Expected keys are DERIVED from the registry's source lists (the same
// *SourceNames() the jobs init() registers), never hand-listed: adding a
// source or an outcome keeps this true. Each series must also appear at 0
// in the flat-text metrics output.
//
// Mutation: revert the warmAlertBoundedMetrics pre-touch loop
// (metrics.go:1320) to the four-outcome slice and the registry assertion
// fails. Revert only the FormatMetrics outcome loop (metrics.go:964) to the
// four-outcome slice and the flat-text assertion fails.
func TestP2_Pretouch_PanicOutcome_AllSources(t *testing.T) {
	// Save/restore Cfg fields that TestMain set up — engine.Init replaces
	// Cfg with the passed Config{} (same pattern as TestF3).
	origHTTPClient := engine.Cfg.HTTPClient
	origFetchTimeout := engine.Cfg.FetchTimeout
	engine.Init(engine.Config{})
	engine.Cfg.HTTPClient = origHTTPClient
	engine.Cfg.FetchTimeout = origFetchTimeout

	snap := engine.GetMetrics()
	formatted := engine.FormatMetrics()

	kinds := map[string][]string{
		"bounty":    BountySourceNames(),
		"security":  SecuritySourceNames(),
		"freelance": FreelanceSourceNames(),
	}
	for kind, sources := range kinds {
		for _, src := range sources {
			key := "hunt_source_outcome_total{kind=" + kind + ",source=" + src +
				",outcome=" + engine.SourceOutcomePanic + "}"
			if !strings.Contains(formatted, key+" 0\n") {
				t.Errorf("flat-text metrics must emit %s at 0", key)
			}
			v, ok := snap[key]
			if !ok {
				t.Errorf("P2 FAIL: %s not pre-touched by warmAlertBoundedMetrics — series must exist at 0", key)
				continue
			}
			if v != 0 {
				t.Errorf("P2 FAIL: pre-touched %s must be 0, got %d", key, v)
			}
		}
	}
}
