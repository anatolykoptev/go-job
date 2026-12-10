package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/anatolykoptev/go_job/internal/engine"
)

const (
	himalayasAPIURL   = "https://himalayas.app/jobs/api"
	himalayasCacheKey = "himalayas_jobs"
	// maxLoggedHimalayasSalaryPeriods bounds the distinct free-text period values
	// carried by the per-response warning; the full count remains in rows.
	maxLoggedHimalayasSalaryPeriods = 5
)

type himalayasResponse struct {
	Jobs  []himalayasJob `json:"jobs"`
	Total int            `json:"totalCount"`
}

type himalayasJob struct {
	Title          string   `json:"title"`
	CompanyName    string   `json:"companyName"`
	ApplicationURL string   `json:"applicationLink"`
	Categories     []string `json:"categories"`
	Seniority      []string `json:"seniority"`
	// MinSalary/MaxSalary are nullable and may be fractional (himalayas returns
	// null for undisclosed salaries and a fractional number for hourly rates,
	// e.g. 26.5). Declaring int made encoding/json abort the WHOLE Unmarshal on
	// the first fractional value, losing every himalayas job on every cycle.
	// *float64 accepts null (→ nil) and any number; annualizeHimalayasSalary
	// converts to the annual int engine.FreelanceJob.SalaryMin/Max expects.
	MinSalary    *float64        `json:"minSalary"`
	MaxSalary    *float64        `json:"maxSalary"`
	SalaryPeriod string          `json:"salaryPeriod"`
	PubDate      json.RawMessage `json:"pubDate"`
	Excerpt      string          `json:"excerpt"`
}

// SearchHimalayas fetches jobs from Himalayas. Results are cached.
func SearchHimalayas(ctx context.Context, query string, limit int) ([]engine.FreelanceJob, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	cacheKey := himalayasCacheKey
	if query != "" {
		cacheKey = himalayasCacheKey + "_" + query
	}

	if cached, ok := engine.CacheLoadJSON[[]engine.FreelanceJob](ctx, cacheKey); ok {
		slog.Debug("himalayas: using cached results", slog.Int("results", len(cached)))
		if len(cached) > limit {
			cached = cached[:limit]
		}
		return cached, nil
	}

	jobs, err := fetchHimalayas(ctx, query, limit)
	if err != nil {
		return nil, err
	}

	engine.CacheStoreJSON(ctx, cacheKey, "", jobs)
	if len(jobs) > limit {
		jobs = jobs[:limit]
	}

	slog.Debug("himalayas: fetch complete", slog.Int("results", len(jobs)))
	return jobs, nil
}

func fetchHimalayas(ctx context.Context, query string, limit int) ([]engine.FreelanceJob, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, engine.Cfg.FetchTimeout)
	defer cancel()

	params := url.Values{}
	if query != "" {
		params.Set("q", query)
	}
	params.Set("limit", strconv.Itoa(limit))

	apiURL := himalayasAPIURL + "?" + params.Encode()

	// Route through the hardened proxy fetcher (DirectFirst Chrome-TLS -> Webshare
	// proxy pool -> oxbrowser/byparr CF-solver). himalayas.app sits behind Cloudflare
	// which fingerprints the TLS ClientHello (JA3); the stdlib http.Client has a
	// bot-signature JA3 even with a spoofed Chrome User-Agent, reliably returning 403.
	body, err := engine.FetchProxyBody(fetchCtx, apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("himalayas fetch failed: %w", err)
	}

	return parseHimalayasResponse(body)
}

func parseHimalayasResponse(data []byte) ([]engine.FreelanceJob, error) {
	var resp himalayasResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("himalayas: JSON parse failed: %w", err)
	}

	if len(resp.Jobs) == 0 {
		return nil, nil
	}

	jobs := make([]engine.FreelanceJob, 0, len(resp.Jobs))
	unrecognisedPeriods := map[string]struct{}{}
	unrecognisedRows := 0
	for _, hj := range resp.Jobs {
		if hj.ApplicationURL == "" {
			continue
		}
		if !himalayasPeriodRecognised(hj.SalaryPeriod) {
			unrecognisedRows++
			unrecognisedPeriods[hj.SalaryPeriod] = struct{}{}
			engine.IncrHimalayasUnrecognisedSalaryPeriod()
		}
		tags := hj.Categories
		if len(hj.Seniority) > 0 {
			tags = append(tags, hj.Seniority...)
		}
		jobs = append(jobs, engine.FreelanceJob{
			Title:     hj.Title,
			Company:   hj.CompanyName,
			URL:       hj.ApplicationURL,
			Tags:      tags,
			SalaryMin: annualizeHimalayasSalary(hj.MinSalary, hj.SalaryPeriod),
			SalaryMax: annualizeHimalayasSalary(hj.MaxSalary, hj.SalaryPeriod),
			Source:    "himalayas",
			Posted:    parsePubDate(hj.PubDate),
		})
	}

	if unrecognisedRows > 0 {
		periods := make([]string, 0, len(unrecognisedPeriods))
		for period := range unrecognisedPeriods {
			periods = append(periods, period)
		}
		sort.Strings(periods)
		omitted := 0
		if len(periods) > maxLoggedHimalayasSalaryPeriods {
			omitted = len(periods) - maxLoggedHimalayasSalaryPeriods
			periods = periods[:maxLoggedHimalayasSalaryPeriods]
		}
		slog.Warn("himalayas: rows with unrecognised salaryPeriod, failing salaries closed to 0",
			slog.Int("rows", unrecognisedRows),
			slog.Any("periods", periods),
			slog.Int("omitted_periods", omitted))
	}

	return jobs, nil
}

// annualizeHimalayasSalary converts a nullable fractional himalayas salary to
// the int annual figure engine.FreelanceJob.SalaryMin/Max expects. Returns 0
// for nil (undisclosed).
//
// salaryPeriod is honoured (case-insensitively): "hourly" rates are normalised
// to annual using the conventional 2080-hour US full-time equivalent (40 h/wk ×
// 52 wk) so hourly and annual listings are comparable in the same field.
// "annual" and "yearly" (a plausible API synonym) plus the empty string (for
// back-compat with sources that omit the field) pass through as-is. Any other
// period (daily, weekly, monthly, …) returns 0 — we do not invent a conversion
// factor for unknown periods. The parse loop counts each affected row in
// gojob_himalayas_unrecognised_salary_period_total{recognised="false"} and one
// per-response slog.Warn names the distinct periods so a silent salary-NULL at
// scale is observable in both metrics and logs.
//
// 0 means "undisclosed" on the freelance path, and it is not free: nullInt at
// hunt/store.go:664 writes NULL for BudgetMin/BudgetMax, the row is stored and
// upserted — but isUrgentFreelance (opportunity_ingest.go:55) returns false
// when BudgetMax == 0, so applyFreelanceNotifyPolicy counts it as suppressed
// and it gets NO individual Telegram card. Failing closed therefore costs the
// notification, not merely the "Budget: $N" line; telegram.go:419's zero
// branch is unreachable for these rows because the gate sits one layer above
// it. That trade is still the right one — before this fix the rows were lost
// wholesale at decode — but it is a real cost, not a cosmetic one.
//
// himalayas rows are engine.FreelanceJob → hunt.Freelance and never enter the
// hunt.Job path, so none of that pipeline's salary handling applies here.
func annualizeHimalayasSalary(v *float64, period string) int {
	if v == nil {
		return 0
	}
	mult, ok := himalayasAnnualMultiplier(period)
	if !ok {
		// daily, weekly, monthly, … — fail closed (0 = undisclosed) rather
		// than pass an unknown period through as annual. Counting and logging
		// happen once per row/response in parseHimalayasResponse, not once per
		// min/max call here.
		return 0
	}
	return int(math.Round(*v * mult))
}

// himalayasAnnualMultiplier is the single definition of which salaryPeriod
// values have a conversion: hourly (2080 h/yr), annual/yearly/empty (as-is).
// Both the conversion and the unrecognised-period telemetry derive from it, so
// a period cannot be converted without being counted as recognised, or the
// reverse.
func himalayasAnnualMultiplier(period string) (float64, bool) {
	switch strings.ToLower(period) {
	case "hourly":
		return 2080, true
	case "annual", "yearly", "":
		return 1, true
	default:
		return 0, false
	}
}

// himalayasPeriodRecognised reports whether salaryPeriod has a conversion
// annualizeHimalayasSalary can apply confidently.
func himalayasPeriodRecognised(period string) bool {
	_, ok := himalayasAnnualMultiplier(period)
	return ok
}

// parsePubDate handles pubDate as either a JSON string or a Unix timestamp number.
func parsePubDate(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 1 && s[0] == '"' {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			return str
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n > 1e12 {
			n /= 1000
		}
		return time.Unix(n, 0).UTC().Format(time.RFC3339)
	}
	return s
}
