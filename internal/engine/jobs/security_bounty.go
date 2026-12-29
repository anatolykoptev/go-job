package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/anatolykoptev/go_job/internal/engine"
)

const securityCacheKey = "security_programs"

// securityBodyLimit is the DoS ceiling for security-source response bodies
// (hackerone/bugcrowd/intigriti/yeswehack/federacy via security_bounty.go, and
// the immunefi/sherlock/gowowa_render readers that share this cap).
//
// hackerone_data.json measured 17,777,018 bytes (17.8 MB) on 2026-07-30 and
// grows over time; the old 10 MB cap silently truncated it (io.LimitReader
// stops without error), producing a misleading "parse failed" log. 64 MiB
// gives ~3.6x headroom over the measured size and matches the ATS board
// ceiling (atsBoardMaxBytes). A var (not const) so truncation tests can
// override it with a small cap, mirroring atsBoardMaxBytes.
var securityBodyLimit int64 = 64 * 1024 * 1024 // 64 MiB

var securitySources = []struct {
	url      string
	platform string
	parser   func([]byte) ([]engine.SecurityProgram, error)
}{
	{
		url:      "https://raw.githubusercontent.com/arkadiyt/bounty-targets-data/main/data/hackerone_data.json",
		platform: sourceHackerOne,
		parser:   parseHackerOneData,
	},
	{
		url:      "https://raw.githubusercontent.com/arkadiyt/bounty-targets-data/main/data/bugcrowd_data.json",
		platform: "bugcrowd",
		parser:   parseBugcrowdData,
	},
	{
		url:      "https://raw.githubusercontent.com/arkadiyt/bounty-targets-data/main/data/intigriti_data.json",
		platform: "intigriti",
		parser:   parseIntigritiData,
	},
	{
		url:      "https://raw.githubusercontent.com/arkadiyt/bounty-targets-data/main/data/yeswehack_data.json",
		platform: "yeswehack",
		parser:   parseYesWeHackData,
	},
	{
		url:      "https://raw.githubusercontent.com/arkadiyt/bounty-targets-data/main/data/federacy_data.json",
		platform: "federacy",
		parser:   parseFederacyData,
	},
}

// SearchSecurityPrograms fetches bug bounty programs from multiple platforms.
// Results are cached.
func SearchSecurityPrograms(ctx context.Context, limit int) ([]engine.SecurityProgram, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}

	if cached, ok := engine.CacheLoadJSON[[]engine.SecurityProgram](ctx, securityCacheKey); ok {
		slog.Debug("security: using cached results", slog.Int("results", len(cached)))
		if len(cached) > limit {
			cached = cached[:limit]
		}
		return cached, nil
	}

	programs, cacheable, err := fetchAllSecurityPrograms(ctx)
	if err != nil {
		return nil, err
	}

	if cacheable {
		engine.CacheStoreJSON(ctx, securityCacheKey, "", programs)
	}
	if len(programs) > limit {
		programs = programs[:limit]
	}

	slog.Debug("security: fetch complete", slog.Int("results", len(programs)))
	return programs, nil
}

// The second result tells on-demand callers whether to cache the rows.
// Keep the existing cache policy for ordinary upstream errors, but never
// turn a recovered parser panic into a cache hit for the next request.
func fetchAllSecurityPrograms(ctx context.Context) ([]engine.SecurityProgram, bool, error) {
	cacheable := true
	var all []engine.SecurityProgram
	var lastErr error
	var failedCount int

	for _, src := range securitySources {
		data, err := fetchSecuritySource(ctx, src.url)
		if err != nil {
			engine.IncrHuntSourceOutcome("security", src.platform, "fetch_error")
			slog.Warn("security: source fetch failed",
				slog.String("platform", src.platform),
				slog.Any("error", err))
			lastErr = err
			failedCount++
			continue
		}

		programs, perr, panicked := callSourceGuarded("security", src.platform, func() ([]engine.SecurityProgram, error) {
			return src.parser(data)
		})
		if panicked {
			cacheable = false
			lastErr = perr
			failedCount++
			continue
		}
		if perr != nil {
			engine.IncrHuntSourceOutcome("security", src.platform, "parse_error")
			slog.Warn("security: parse failed",
				slog.String("platform", src.platform),
				slog.Any("error", perr))
			lastErr = perr
			failedCount++
			continue
		}

		if len(programs) > 0 {
			engine.IncrHuntSourceOutcome("security", src.platform, "ok")
			engine.SetHuntSourceLastSuccess("security", src.platform)
		} else {
			engine.IncrHuntSourceOutcome("security", src.platform, "empty")
		}
		all = append(all, programs...)
	}

	// Do NOT launder partial failure: if most BTD sources failed, log it
	// explicitly so an operator reading the logs sees the degradation. The
	// per-source outcome metrics already make it visible in Prometheus; this
	// log line makes it visible in container logs without reading them by hand.
	if failedCount > 0 {
		slog.Warn("security: partial BTD fan-out failure",
			slog.Int("failed", failedCount),
			slog.Int("total", len(securitySources)),
			slog.Int("rows", len(all)),
		)
	}

	if len(all) == 0 && lastErr != nil {
		return nil, false, fmt.Errorf("security: all sources failed: %w", lastErr)
	}

	return all, cacheable, nil
}

func fetchSecuritySource(ctx context.Context, url string) ([]byte, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, engine.Cfg.FetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", engine.UserAgentBot)

	resp, err := engine.Cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("security request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("security source returned status %d", resp.StatusCode)
	}

	body, err := readLimitedBody(resp.Body, securityBodyLimit)
	if err != nil {
		// Hitting the read cap is a loud, correctly-attributed failure (not a
		// confusing downstream JSON parse error), but fetchAllSecurityPrograms
		// swallows it when a sibling source succeeds. Bump the per-platform
		// truncation counter so the failure is visible in Prometheus regardless.
		//
		// NOTE: this covers ONLY the truncation exit. The ATS fetchers
		// (ats.go:555/567/574/577 and the lever/ashby siblings) additionally
		// increment at the transport, status, and parse exits — four exits per
		// platform. Full parity for the security fetcher (status + transport +
		// parse exits, plus widening validSecurityFetchErrorReasons) is a
		// follow-up, not this round.
		if isBodyTruncated(err) {
			engine.IncrSecurityFetchErrors(securityPlatformForURL(url), "truncated")
		}
		return nil, fmt.Errorf("security: read body: %w", err)
	}

	return body, nil
}

// securityPlatformForURL maps a security source URL to its platform label by
// looking up securitySources. Returns "unknown" if the URL is not in the list
// (the metric cardinality guard in IncrSecurityFetchErrors drops it).
func securityPlatformForURL(url string) string {
	for _, src := range securitySources {
		if src.url == url {
			return src.platform
		}
	}
	return "unknown"
}
