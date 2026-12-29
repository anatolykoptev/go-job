package cache

import (
	"log/slog"
	"sync"
	"weak"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// cacheValidatorEvictTotal counts L1 entries evicted because the caller's
// Validator hook (passed to GetIfValid) reported them stale.
//
// reason is a free-form, low-cardinality label: the package emits "stale" by
// default. Future per-caller reasons (e.g. "modtime_changed", "etag_drift")
// can be added by exposing a recordValidatorEvict variant if a real need
// surfaces — keep cardinality bounded by validating reason against a known set.
var cacheValidatorEvictTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "cache_validator_evict_total",
		Help: "Total L1 entries evicted because GetIfValid's Validator returned false.",
	},
	[]string{"reason"},
)

// recordValidatorEvict increments the validator-evict counter for the given
// reason. Reason should be a stable, low-cardinality label.
func recordValidatorEvict(reason string) {
	cacheValidatorEvictTotal.WithLabelValues(reason).Inc()
}

// MetricsConfig configures opt-in Prometheus metric publication for a Cache
// instance. Construct via WithMetrics. A nil *MetricsConfig (or unset
// Config.Metrics) disables emission entirely — no goroutine, no allocation,
// no Prometheus registration cost.
type MetricsConfig struct {
	reg  prometheus.Registerer
	name string
}

// WithMetrics returns a *MetricsConfig that wires the Cache to publish its
// Stats() snapshot as Prometheus metrics on the given Registerer. The name
// is required and labels every metric (cache="<name>"); two Cache instances
// sharing the same Registerer must use distinct names — otherwise the second
// New() call panics on duplicate registration. Pass nil reg or empty name to
// disable: the returned *MetricsConfig is nil-equivalent, no registration.
//
// Unregistration on Close is final: it runs once and is never retried, so a
// custom Registerer must remove collectors reliably on the first Unregister
// call or the name stays pinned (the one-shot warning on Close reports it).
//
// The published shape (CounterFunc-based, evaluated lazily on each scrape):
//
//	gokit_cache_hits_total{cache="<name>",tier="L1"}
//	gokit_cache_hits_total{cache="<name>",tier="L2"}
//	gokit_cache_misses_total{cache="<name>",tier="L1"}
//	gokit_cache_misses_total{cache="<name>",tier="L2"}
//	gokit_cache_evictions_total{cache="<name>"}
//	gokit_cache_size{cache="<name>"} (gauge — current L1 entry count)
//
// Counters are monotonic since cache construction.
func WithMetrics(reg prometheus.Registerer, name string) *MetricsConfig {
	if reg == nil || name == "" {
		return nil
	}
	return &MetricsConfig{reg: reg, name: name}
}

// registerCacheMetrics wires the CounterFunc/GaugeFunc instances for c on
// mc.reg. Called once from New when cfg.Metrics is non-nil. Reads atomic
// counters directly on each Prometheus scrape — no goroutine, no polling.
//
// Every closure reads c through a weak pointer (weak.Make, the same pattern
// the cleanup goroutine in New uses) and NEVER captures c strongly: a strong
// capture would let the Registerer pin the Cache in memory and defeat the
// runtime.SetFinalizer(c, ...) safety net in New for caches dropped without
// Close(). A closed-over weak value reads nil once the Cache has been
// collected, and the closures then report 0.
//
// The returned unregister func removes all collectors from mc.reg (Cache.Close
// calls it). It captures only the collectors and the registerer — never c —
// so storing it on the Cache cannot pin the Cache either. The unregister
// body runs once (sync.Once): a second call (a second explicit Close) is
// a silent no-op, so the one-shot warning below cannot fire twice for what
// is a normal, documented double Close.
//
// The once is FINAL — there is no retry. A collector whose Unregister
// returned false is NOT retried by a later call: the standard Prometheus
// Registry returns false only for a collector that is not registered, so for
// it a retry could never succeed anyway. A custom Registerer must therefore
// make Unregister removal reliable on the first call; if it cannot (transient
// removal failure), the WithMetrics name stays pinned — which is exactly what
// the one-shot warning below reports. That contract is not supported beyond
// the warning: registerCacheMetrics deliberately does not retry.
//
// Panics on duplicate registration (Prometheus contract); callers MUST give
// each Cache a unique name when sharing a Registerer.
//
// wp is created once by New and shared with the cleanup goroutine — see the
// weak-pointer rationale in New.
func registerCacheMetrics(wp weak.Pointer[Cache], mc *MetricsConfig) func() {
	labels := prometheus.Labels{"cache": mc.name}

	hitsL1 := prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name:        "gokit_cache_hits_total",
		Help:        "Total cache hits per tier.",
		ConstLabels: mergeLabels(labels, prometheus.Labels{"tier": "L1"}),
	}, func() float64 {
		if cc := wp.Value(); cc != nil {
			return float64(cc.hits.Load())
		}
		return 0
	})

	hitsL2 := prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name:        "gokit_cache_hits_total",
		Help:        "Total cache hits per tier.",
		ConstLabels: mergeLabels(labels, prometheus.Labels{"tier": "L2"}),
	}, func() float64 {
		if cc := wp.Value(); cc != nil {
			return float64(cc.l2hits.Load())
		}
		return 0
	})

	missesL1 := prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name:        "gokit_cache_misses_total",
		Help:        "Total cache misses per tier.",
		ConstLabels: mergeLabels(labels, prometheus.Labels{"tier": "L1"}),
	}, func() float64 {
		if cc := wp.Value(); cc != nil {
			return float64(cc.misses.Load())
		}
		return 0
	})

	missesL2 := prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name:        "gokit_cache_misses_total",
		Help:        "Total cache misses per tier.",
		ConstLabels: mergeLabels(labels, prometheus.Labels{"tier": "L2"}),
	}, func() float64 {
		if cc := wp.Value(); cc != nil {
			return float64(cc.l2misses.Load())
		}
		return 0
	})

	evictions := prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name:        "gokit_cache_evictions_total",
		Help:        "Total L1 entries evicted (capacity, expiry, weight, idle, explicit).",
		ConstLabels: labels,
	}, func() float64 {
		if cc := wp.Value(); cc != nil {
			return float64(cc.evictions.Load())
		}
		return 0
	})

	l2Available := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "gokit_cache_l2_available",
		Help:        "1 if the L2 (Redis) tier is configured and active, 0 if L1-only (incl. silent Redis-connect downgrade).",
		ConstLabels: labels,
	}, func() float64 {
		if cc := wp.Value(); cc != nil && cc.L2Available() {
			return 1
		}
		return 0
	})

	size := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "gokit_cache_size",
		Help:        "Current number of entries in L1.",
		ConstLabels: labels,
	}, func() float64 {
		if cc := wp.Value(); cc != nil {
			cc.mu.Lock()
			n := len(cc.items)
			cc.mu.Unlock()
			return float64(n)
		}
		return 0
	})

	mc.reg.MustRegister(hitsL1, hitsL2, missesL1, missesL2, evictions, l2Available, size)

	var once sync.Once
	return func() {
		once.Do(func() {
			failed := 0
			for _, col := range []prometheus.Collector{
				hitsL1, hitsL2, missesL1, missesL2, evictions, l2Available, size,
			} {
				if !mc.reg.Unregister(col) {
					failed++
				}
			}
			if failed > 0 {
				slog.Warn("cache: metrics collectors were not registered on unregister; the WithMetrics name may stay pinned",
					slog.String("name", mc.name),
					slog.Int("count", failed),
				)
			}
		})
	}
}

// mergeLabels returns a new Labels with the union of a and b. b wins on conflict.
func mergeLabels(a, b prometheus.Labels) prometheus.Labels {
	out := make(prometheus.Labels, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
