package jobs

import (
	"errors"
	"strings"

	linkedin "github.com/anatolykoptev/go-linkedin"
)

// linkedInBlockKind classifies a LinkedIn response into a block category.
type linkedInBlockKind int

const (
	liOK           linkedInBlockKind = iota // 200 clean — no block markers
	liRateLimited                           // 429 — transient, retry after backoff
	liHardBlock                             // 403/999/401 — account/IP banned
	liChallenge                             // 302 authwall/checkpoint or 200 challenge body
	liNetworkError                          // transport error (no HTTP response) — cascade-level only
)

// String renders the kind for logs/alerting (distinguishes rate-limit vs
// hard-block vs network-down in cascade observability).
func (k linkedInBlockKind) String() string {
	switch k {
	case liOK:
		return "ok"
	case liRateLimited:
		return "rate_limited"
	case liHardBlock:
		return "hard_block"
	case liChallenge:
		return "challenge"
	case liNetworkError:
		return "network_error"
	default:
		return "unknown"
	}
}

// linkedInBlockMarkers are case-insensitive body substrings that indicate a
// challenge / auth wall on a 200 response.
var linkedInBlockMarkers = []string{
	"authwall",
	"checkpoint",
	"challenge",
	"captcha",
	"security verification",
}

// classifyLinkedInResponse classifies an HTTP response from LinkedIn into a
// block kind. Status is classified first; for 200 responses the body is
// scanned for challenge markers.
//
// Rules:
//   - 302 → liChallenge (LinkedIn 302 from API always redirects to authwall/checkpoint).
//   - 401/403 → liHardBlock.
//   - 429 → liRateLimited.
//   - 999 → liHardBlock.
//   - 200 + body contains any block marker (case-insensitive) → liChallenge.
//   - 200 otherwise → liOK.
//   - status >= 400 (unhandled 4xx/5xx like 404/500/502/503) → liHardBlock.
//   - status >= 300 (non-302 3xx redirect — LinkedIn redirects to authwall/checkpoint) → liChallenge.
//   - otherwise (2xx like 204) → liOK.
//
// The default-by-range classification is critical: the cascade tier funcs
// return (status, body, nil) for ANY status, so a 503/500 error page MUST
// classify as a hard block — otherwise the cascade short-circuits on the error
// page, records a breaker success on a failure, and returns the error-page
// body to MCP tools as a false success (issue #291).
func classifyLinkedInResponse(status int, body []byte) linkedInBlockKind {
	if isLinkedInHardRefusalStatus(status) {
		return liHardBlock
	}
	switch status {
	case 200:
		lb := strings.ToLower(string(body))
		for _, marker := range linkedInBlockMarkers {
			if strings.Contains(lb, marker) {
				return liChallenge
			}
		}
		return liOK
	case 302:
		// LinkedIn 302 from the API always redirects to authwall/checkpoint.
		// When a body is available, verify; otherwise default to challenge.
		if len(body) > 0 {
			lb := strings.ToLower(string(body))
			if strings.Contains(lb, "authwall") || strings.Contains(lb, "checkpoint") {
				return liChallenge
			}
		}
		return liChallenge
	case 429:
		return liRateLimited
	default:
		// Unhandled statuses classified by range so error pages don't masquerade
		// as success. See issue #291.
		switch {
		case status >= 400:
			return liHardBlock
		case status >= 300:
			return liChallenge
		default:
			return liOK
		}
	}
}

// classifyLinkedInError maps a go-linkedin Voyager error to a block kind via
// errors.As on the typed Voyager errors returned since go-linkedin v0.4.9.
// Replaces the previous regex/substring matching of error strings, which broke
// silently on any wording change and could not see through error wrapping
// (review finding #299).
//
//   - *linkedin.VoyagerHTMLResponseError → liChallenge (200 with HTML authwall/challenge body).
//   - *linkedin.VoyagerStatusError        → classifyLinkedInResponse(vse.Status, nil) (reuses
//     the shared status classifier so 401/403/999/429/etc mapping lives in ONE place).
//   - nil or any non-Voyager error → liOK (not an auth signal).
func classifyLinkedInError(err error) linkedInBlockKind {
	if err == nil {
		return liOK
	}
	var vhe *linkedin.VoyagerHTMLResponseError
	if errors.As(err, &vhe) {
		return liChallenge
	}
	var vse *linkedin.VoyagerStatusError
	if errors.As(err, &vse) {
		return classifyLinkedInResponse(vse.Status, nil)
	}
	return liOK
}

// errLinkedInCascadeExhausted is returned when all cascade tiers return non-OK.
var errLinkedInCascadeExhausted = errors.New("linkedin cascade exhausted: all tiers blocked")

// isLinkedInHardRefusalStatus reports whether status is an explicit LinkedIn
// refusal (401/403/999), as opposed to a 4xx/5xx error page that
// classifyLinkedInResponse also maps to liHardBlock by range.
func isLinkedInHardRefusalStatus(status int) bool {
	switch status {
	case 401, 403, 999:
		return true
	default:
		return false
	}
}

// isLinkedInRefusal reports whether a classified tier outcome is a genuine
// upstream refusal (403/999/401 hard-block, 429, or a bot challenge). Other
// non-OK outcomes — notably 5xx error pages and transport failures — exhaust
// the cascade but are not upstream refusals.
func isLinkedInRefusal(status int, kind linkedInBlockKind) bool {
	switch kind {
	case liRateLimited, liChallenge:
		return true
	case liHardBlock:
		return isLinkedInHardRefusalStatus(status)
	default:
		return false
	}
}
