package engine

import (
	"strings"
	"testing"

	kitmetrics "github.com/anatolykoptev/go-kit/metrics"
)

// TestMetricHimalayasUnrecognisedSalaryPeriod_ConstDefined pins the exported
// metric base name. Prometheus exposition adds the gojob_ namespace.
func TestMetricHimalayasUnrecognisedSalaryPeriod_ConstDefined(t *testing.T) {
	if MetricHimalayasUnrecognisedSalaryPeriod != "himalayas_unrecognised_salary_period_total" {
		t.Errorf("MetricHimalayasUnrecognisedSalaryPeriod = %q", MetricHimalayasUnrecognisedSalaryPeriod)
	}
}

// TestIncrHimalayasUnrecognisedSalaryPeriod_RegistryLands swaps in an isolated
// in-memory registry and asserts the helper lands on the fixed bounded label.
func TestIncrHimalayasUnrecognisedSalaryPeriod_RegistryLands(t *testing.T) {
	orig := reg
	t.Cleanup(func() { reg = orig })
	reg = kitmetrics.NewRegistry()

	IncrHimalayasUnrecognisedSalaryPeriod()
	IncrHimalayasUnrecognisedSalaryPeriod()

	key := MetricHimalayasUnrecognisedSalaryPeriod + "{recognised=false}"
	if got := reg.Snapshot()[key]; got != 2 {
		t.Errorf("%s = %d, want 2", key, got)
	}
}

// TestHimalayasUnrecognisedSalaryPeriod_PreRegistered asserts both exposition
// surfaces know the fixed-label series before the first bad response: the real
// Prometheus bridge receives a zero-valued series, and the flat text endpoint
// lists the key at zero.
func TestHimalayasUnrecognisedSalaryPeriod_PreRegistered(t *testing.T) {
	orig := reg
	t.Cleanup(func() { reg = orig })
	reg = kitmetrics.NewRegistry()

	warmAlertBoundedMetrics()

	key := MetricHimalayasUnrecognisedSalaryPeriod + "{recognised=false}"
	if v, ok := reg.Snapshot()[key]; !ok || v != 0 {
		t.Errorf("warm-up series %q missing/non-zero (present=%v value=%d)", key, ok, v)
	}
	if !strings.Contains(FormatMetrics(), key+" 0\n") {
		t.Errorf("FormatMetrics must pre-touch %q at zero", key)
	}
}
