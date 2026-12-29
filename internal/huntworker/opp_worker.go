package huntworker

import (
	"context"
	"log/slog"
	"time"

	"github.com/anatolykoptev/go-kit/env"
	"github.com/anatolykoptev/go_job/internal/engine"
	"github.com/anatolykoptev/go_job/internal/engine/jobs"
	"github.com/anatolykoptev/go_job/internal/hunt"
)

// OppWorker runs a periodic ingest cycle for security programs, bounties, and
// freelance projects. Separate from the ATS Worker (job boards) so each runs
// on its own interval without coupling.
//
// Gate: HUNT_OPP_INGEST_ENABLED (default true).
// Interval: HUNT_OPP_INGEST_INTERVAL (default 12h).
//
// On each cycle it calls the unlimited-fetch helpers in engine/jobs:
//   - FetchAllSecurityUnlimited → PersistSecurity
//   - FetchAllBountiesUnlimited → PersistBounties
//   - FetchAllFreelanceUnlimited → PersistFreelanceJobs
//
// The persist functions own the notify policy (backfill guard + isUrgent gate)
// so both the scheduled and on-demand paths share identical behaviour.
type OppWorker struct {
	interval time.Duration
}

// cycleSecurityHook is a test-only seam: when non-nil it is called inside the
// security closure of runCycle before the fetch, allowing tests to inject panics
// and verify the recover() guard actually catches them.
// Must be nil in production — set only in test code.
var cycleSecurityHook func()

// NewOppWorker builds an OppWorker from env vars.
func NewOppWorker() *OppWorker {
	return &OppWorker{
		interval: env.MustDuration("HUNT_OPP_INGEST_INTERVAL", 12*time.Hour),
	}
}

// Run blocks until ctx is cancelled, firing a cycle every interval.
// Runs one cycle immediately at startup so the DB is populated before the
// first tick (mirrors the ATS Worker.Run pattern).
func (w *OppWorker) Run(ctx context.Context) {
	slog.Info("opp worker: starting", slog.Duration("interval", w.interval))

	w.runCycle(ctx)

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			slog.Info("opp worker: stopping")
			return
		case <-ticker.C:
			w.runCycle(ctx)
		}
	}
}

// runCycle executes one full ingest cycle for all three opportunity kinds.
// Panic isolation is two-layered. Inside each kind, every source fn runs under
// its own defer-recover (jobs.callSourceGuarded), so a panic in one source
// (e.g. a malformed parser response) costs only that source: the remaining
// sources of that kind still run and the kind's Persist* call still receives
// the rows gathered before the panic. On top of that, each kind runs in its
// own closure with a defer-recover, so anything that escapes a source guard
// still cannot abort the remaining kinds or prevent the next scheduled cycle.
// Mirrors the per-platform panic isolation in the ATS Worker.
func (w *OppWorker) runCycle(ctx context.Context) {
	start := time.Now()
	slog.Info("opp worker: cycle start")

	var secSummary, bountySummary, freelanceSummary jobs.SourceSummary

	// Security programs (BTD 5 sources + Immunefi + Sherlock + Cantina + Code4rena)
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("opp worker: recovered panic",
					slog.String("kind", "security"),
					slog.Any("panic", r),
				)
			}
		}()
		if cycleSecurityHook != nil {
			cycleSecurityHook()
		}
		var secPrograms []engine.SecurityProgram
		secPrograms, secSummary = jobs.FetchAllSecurityUnlimited(ctx)
		jobs.PersistSecurity(ctx, secPrograms)
	}()

	// Bounties (Opire + BountyHub + Boss + Lightning + Collaborators)
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("opp worker: recovered panic",
					slog.String("kind", "bounty"),
					slog.Any("panic", r),
				)
			}
		}()
		var bounties []engine.BountyListing
		bounties, bountySummary = jobs.FetchAllBountiesUnlimited(ctx)
		jobs.PersistBounties(ctx, bounties)
	}()

	// Freelance (RemoteOK + Himalayas)
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("opp worker: recovered panic",
					slog.String("kind", "freelance"),
					slog.Any("panic", r),
				)
			}
		}()
		var freelance []engine.FreelanceJob
		freelance, freelanceSummary = jobs.FetchAllFreelanceUnlimited(ctx)
		jobs.PersistFreelanceJobs(ctx, freelance)
	}()

	slog.Info("opp worker: cycle complete",
		slog.Duration("elapsed", time.Since(start)),
		slog.Any("security_sources", secSummary),
		slog.Any("bounty_sources", bountySummary),
		slog.Any("freelance_sources", freelanceSummary),
	)
}

// StartOpportunityWorker starts the opportunity ingest worker in a background
// goroutine when HUNT_OPP_INGEST_ENABLED is true (default true) and the hunt
// store is available (non-nil — DB configured). Noop otherwise.
// Must be called after engine.SetHuntStore.
func StartOpportunityWorker(ctx context.Context, store *hunt.Store) {
	if !env.MustBool("HUNT_OPP_INGEST_ENABLED", true) {
		slog.Debug("opp worker: disabled (HUNT_OPP_INGEST_ENABLED=false)")
		return
	}
	if store == nil {
		slog.Warn("opp worker: no store — skipping")
		return
	}
	w := NewOppWorker()
	go w.Run(ctx)
}
