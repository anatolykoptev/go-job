package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/anatolykoptev/go-kit/breaker"
)

// TestRefusalErrorsMatchErrBlocked verifies that both connector refusal
// families remain distinguishable through their existing sentinels while also
// matching the exported blocked classification sentinel.
func TestRefusalErrorsMatchErrBlocked(t *testing.T) {
	if !errors.Is(errCraigslistBlocked, errCraigslistBlocked) {
		t.Fatalf("errors.Is(errCraigslistBlocked, errCraigslistBlocked) = false")
	}
	if !errors.Is(errCraigslistBlocked, ErrBlocked) {
		t.Fatalf("errors.Is(errCraigslistBlocked, ErrBlocked) = false")
	}
	if got, want := errCraigslistBlocked.Error(), "craigslist: blocked (anti-bot refusal detected)"; got != want {
		t.Fatalf("errCraigslistBlocked message = %q, want %q", got, want)
	}

	tierA := func(_ context.Context, _ string, _ map[string]string) (int, []byte, error) {
		return 403, []byte(`forbidden`), nil
	}
	tierB := func(_ context.Context, _ string, _ map[string]string) (int, []byte, error) {
		return 429, []byte(`rate limited`), nil
	}
	withTiers(t, tierA, tierB)
	withBreaker(t, breaker.New(breaker.Options{
		Name:          "test-linkedin-refusal-sentinel",
		FailThreshold: 10,
		OpenDuration:  10 * time.Second,
	}))

	_, err := linkedInRequest(context.Background(), "https://www.linkedin.com/jobs-guest/jobs/api/seeMoreJobPostings/search?keywords=go")
	if err == nil {
		t.Fatal("expected cascade-exhausted error, got nil")
	}
	if !errors.Is(err, errLinkedInCascadeExhausted) {
		t.Errorf("errors.Is(err, errLinkedInCascadeExhausted) = false: %v", err)
	}
	if !errors.Is(err, ErrBlocked) {
		t.Errorf("errors.Is(err, ErrBlocked) = false for a 403/429 cascade: %v", err)
	}
	wantMsg := "linkedin cascade exhausted (last tier=B status=429 kind=rate_limited): linkedin cascade exhausted: all tiers blocked"
	if err.Error() != wantMsg {
		t.Errorf("cascade error message = %q, want %q", err.Error(), wantMsg)
	}
}

// TestLinkedInCascadeNonRefusalDoesNotMatchErrBlocked is the counter-guard:
// 5xx and transport failures exhaust the cascade and still match the legacy
// cascade sentinel, but they are not upstream refusals and must not match
// ErrBlocked.
func TestLinkedInCascadeNonRefusalDoesNotMatchErrBlocked(t *testing.T) {
	tierA := func(_ context.Context, _ string, _ map[string]string) (int, []byte, error) {
		return 503, []byte(`service unavailable`), nil
	}
	tierB := func(_ context.Context, _ string, _ map[string]string) (int, []byte, error) {
		return 0, nil, errors.New("render connection refused")
	}
	withTiers(t, tierA, tierB)
	withBreaker(t, breaker.New(breaker.Options{
		Name:          "test-linkedin-nonrefusal-sentinel",
		FailThreshold: 10,
		OpenDuration:  10 * time.Second,
	}))

	_, err := linkedInRequest(context.Background(), "https://www.linkedin.com/jobs-guest/jobs/api/seeMoreJobPostings/search?keywords=go")
	if err == nil {
		t.Fatal("expected cascade-exhausted error, got nil")
	}
	if !errors.Is(err, errLinkedInCascadeExhausted) {
		t.Errorf("errors.Is(err, errLinkedInCascadeExhausted) = false: %v", err)
	}
	if errors.Is(err, ErrBlocked) {
		t.Errorf("errors.Is(err, ErrBlocked) = true for a 503/transport-only cascade: %v", err)
	}
}

// TestLinkedInCascadeTierARefusalSurvivesTierBTransportError guards the Tier A
// refusal tracking: a Tier A 403 followed by a Tier B transport failure is
// still an upstream refusal and must match ErrBlocked. Removing the Tier A
// `refused` update in linkedInRequest turns this RED.
func TestLinkedInCascadeTierARefusalSurvivesTierBTransportError(t *testing.T) {
	tierA := func(_ context.Context, _ string, _ map[string]string) (int, []byte, error) {
		return 403, []byte(`forbidden`), nil
	}
	tierB := func(_ context.Context, _ string, _ map[string]string) (int, []byte, error) {
		return 0, nil, errors.New("render connection refused")
	}
	withTiers(t, tierA, tierB)
	withBreaker(t, breaker.New(breaker.Options{
		Name:          "test-linkedin-tiera-refusal-sentinel",
		FailThreshold: 10,
		OpenDuration:  10 * time.Second,
	}))

	_, err := linkedInRequest(context.Background(), "https://www.linkedin.com/jobs-guest/jobs/api/seeMoreJobPostings/search?keywords=go")
	if err == nil {
		t.Fatal("expected cascade-exhausted error, got nil")
	}
	if !errors.Is(err, ErrBlocked) {
		t.Errorf("errors.Is(err, ErrBlocked) = false for Tier A 403 + Tier B transport error: %v", err)
	}
}
