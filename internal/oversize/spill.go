package oversize

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/anatolykoptev/go-kit/env"
)

// DefaultThresholdBytes is the size beyond which a payload is spilled to store.
const DefaultThresholdBytes = 24 * 1024

// Envelope is the small object returned to the MCP client when the payload spills.
type Envelope struct {
	OversizeID  int64           `json:"oversize_id"`
	ToolName    string          `json:"tool_name"`
	SizeBytes   int             `json:"size_bytes"`
	SHA256      string          `json:"sha256"`
	ItemCount   int             `json:"item_count,omitempty"`
	Sample      json.RawMessage `json:"sample,omitempty"`
	RetrieveVia string          `json:"retrieve_via"` // the MCP tool that returns the payload: oversize (op=get, id)
	Hint        string          `json:"hint"`
	// Sources carries the per-source outcome of a connector fan-out when the
	// spilling tool opts in via WithSources (job_search). Absent for every
	// tool that does not pass the option.
	Sources json.RawMessage `json:"sources,omitempty"`
}

// SpillOption customises the envelope produced for a spilled payload.
// Options affect only the inline Envelope, never the stored payload
// recovered via the oversize tool (op=get).
type SpillOption func(*spillOptions)

type spillOptions struct {
	sources json.RawMessage
}

// WithSources attaches a per-source outcome list (e.g. job_search's
// []engine.SourceStatus) to the spill envelope so a caller can see which
// sources ran without a second oversize get round-trip.
func WithSources(sources any) SpillOption {
	return func(o *spillOptions) {
		raw, err := json.Marshal(sources)
		if err != nil || string(raw) == "null" {
			return
		}
		o.sources = raw
	}
}

// Storer is the minimal interface MaybeSpill needs (for testability).
type Storer interface {
	Save(ctx context.Context, e Entry) (int64, error)
}

// thresholdBytes reads GO_JOB_OVERSIZE_THRESHOLD_BYTES env, falls back to default.
// Panics if the env var is set to an invalid integer (PF-8 fix).
func thresholdBytes() int {
	return env.MustInt("GO_JOB_OVERSIZE_THRESHOLD_BYTES", DefaultThresholdBytes)
}

// knownListKeys are map keys whose values, if slices, yield item count.
var knownListKeys = []string{"jobs", "bounties", "opportunities", "projects", "results", "items", "data"}

// itemCount tries to count the top-level array length of a payload:
//   - if payload is []any → returns len
//   - if payload is map[string]any with a known list key → returns len of that slice
//
// Returns 0 if the shape is unknown.
func itemCount(payload any) int {
	switch v := payload.(type) {
	case []any:
		return len(v)
	case map[string]any:
		for _, key := range knownListKeys {
			if raw, ok := v[key]; ok {
				if s, ok := raw.([]any); ok {
					return len(s)
				}
			}
		}
	}
	return 0
}

// firstN returns the first n items if payload is a slice-shaped value, else nil.
// The result is a marshalled JSON array of those items.
func firstN(payload any, n int) json.RawMessage {
	var items []any
	switch v := payload.(type) {
	case []any:
		items = v
	case map[string]any:
		for _, key := range knownListKeys {
			if raw, ok := v[key]; ok {
				if s, ok := raw.([]any); ok {
					items = s
					break
				}
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	if n > len(items) {
		n = len(items)
	}
	out, err := json.Marshal(items[:n])
	if err != nil {
		return nil
	}
	return out
}

// MaybeSpill serializes `payload` and decides:
//   - if marshalled length <= threshold → returns payload unchanged
//   - else → Save to store and return *Envelope
//
// Account scope (plan ADR-10): callers pass an account-bound view — in
// production store.ForAccount(aid) — so the spill row is owned by the acting
// account and invisible to every other account. The unscoped *Store has no
// Save method, making unscoped writes unreachable.
//
// Errors from json.Marshal or store.Save are returned; caller is responsible
// for fallback behaviour (likely returning original payload + log).
func MaybeSpill(ctx context.Context, store Storer, toolName string, payload any, opts ...SpillOption) (any, error) {
	var o spillOptions
	for _, opt := range opts {
		opt(&o)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("oversize: marshal: %w", err)
	}
	if len(raw) <= thresholdBytes() {
		return payload, nil
	}
	sum := sha256.Sum256(raw)
	sample := firstN(payload, 3)
	count := itemCount(payload)
	e := Entry{
		ToolName:  toolName,
		Payload:   raw,
		SizeBytes: len(raw),
		SHA256:    hex.EncodeToString(sum[:]),
		Sample:    sample,
		ItemCount: count,
	}
	id, err := store.Save(ctx, e)
	if err != nil {
		return nil, fmt.Errorf("oversize: save: %w", err)
	}
	return &Envelope{
		OversizeID:  id,
		ToolName:    toolName,
		SizeBytes:   len(raw),
		SHA256:      e.SHA256,
		ItemCount:   count,
		Sample:      sample,
		Sources:     o.sources,
		RetrieveVia: "oversize",
		Hint:        fmt.Sprintf("payload spilled to oversize store; call the oversize tool with op=get and id=%d", id),
	}, nil
}
