package jobserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/anatolykoptev/go_job/internal/engine"
	"github.com/anatolykoptev/go_job/internal/oversize"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spillMockStorer is a test double for oversize.Storer capturing saved entries.
type spillMockStorer struct {
	saved []oversize.Entry
	retID int64
}

func (m *spillMockStorer) Save(_ context.Context, e oversize.Entry) (int64, error) {
	m.saved = append(m.saved, e)
	return m.retID, nil
}

// withSpillStore swaps the oversizeStoreFor seam so the spill path runs
// against a mock storer without a database, and restores it on cleanup.
func withSpillStore(t *testing.T, store oversize.Storer) {
	t.Helper()
	orig := oversizeStoreFor
	t.Cleanup(func() { oversizeStoreFor = orig })
	oversizeStoreFor = func(context.Context) (oversize.Storer, bool, error) {
		return store, true, nil
	}
}

// TestJobSearchHandler_Spill_EnvelopeCarriesSources drives the REAL
// runJobSearch normal path with a tiny oversize threshold so the response
// spills, and asserts the inline envelope carries the per-source outcome:
// a spilled response is exactly when the caller most needs to know which
// sources ran.
//
// Revert-red: drop the oversize.WithSources(sources) option at the normal-path
// handleSpill call site in tool_job_search.go and this test goes RED — the
// envelope JSON carries no "sources" key.
func TestJobSearchHandler_Spill_EnvelopeCarriesSources(t *testing.T) {
	t.Setenv("GO_JOB_OVERSIZE_THRESHOLD_BYTES", "10") // everything spills

	const urlA = "https://jobs.lever.co/testco/aaa"
	src := testStructuredSource{
		results:  []engine.SearxngResult{{URL: urlA, Title: "Go Backend", Content: "** Go Backend at TestCo"}},
		listings: []engine.JobListing{{URL: urlA, Title: "Go Backend", Company: "TestCo", Source: "lever"}},
	}
	withTestRegistry(t, src)
	stubSummarize(t, func(_ context.Context, query, _ string, _ int, _ []engine.SearxngResult, _ map[string]string) (*engine.JobSearchOutput, error) {
		return &engine.JobSearchOutput{
			Query:   query,
			Summary: "1 result",
			Jobs:    []engine.JobListing{{Title: "Go Backend", Company: "TestCo", URL: urlA}},
		}, nil
	})

	store := &spillMockStorer{retID: 42}
	withSpillStore(t, store)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	input := engine.JobSearchInput{Query: "spill-envelope-sources-unique-4c1d", Platform: "all"}

	cr, out, err := runJobSearch(ctx, nil, input)
	require.NoError(t, err)
	require.NotNil(t, cr, "tiny threshold: response must spill to an envelope")

	// The typed output is the zero value on the spill path; the envelope in
	// Content is what the caller actually receives.
	require.NotEmpty(t, cr.Content)
	tc, ok := cr.Content[0].(*mcp.TextContent)
	require.True(t, ok, "envelope must be text content, got %T", cr.Content[0])

	var env map[string]any
	require.NoError(t, json.Unmarshal([]byte(tc.Text), &env))
	assert.Equal(t, "job_search", env["tool_name"])
	assert.InEpsilon(t, float64(42), env["oversize_id"], 0.001)

	rawSources, present := env["sources"]
	require.True(t, present, "spilled job_search envelope must carry sources; got envelope: %s", tc.Text)
	sourcesList, ok := rawSources.([]any)
	require.True(t, ok, "sources must be a JSON array, got %T", rawSources)
	require.NotEmpty(t, sourcesList, "sources array must report the fan-out outcome")
	first, ok := sourcesList[0].(map[string]any)
	require.True(t, ok)
	assert.Contains(t, first, "outcome")

	// The zero typed output means the structured content carries no sources —
	// the envelope is the only inline carrier.
	assert.Empty(t, out.Sources)

	// The stored payload for the oversize tool (op=get) is the full JobSearchOutput JSON,
	// unchanged by the envelope decoration.
	require.Len(t, store.saved, 1)
	var stored map[string]any
	require.NoError(t, json.Unmarshal(store.saved[0].Payload, &stored))
	assert.Contains(t, stored, "jobs")
	assert.Contains(t, stored, "sources")
}

// TestJobSearchHandler_Spill_OtherToolEnvelopeHasNoSources verifies the
// shared spill path stays undecorated for tools that do not pass the
// WithSources option: the envelope JSON has no "sources" key at all.
func TestJobSearchHandler_Spill_OtherToolEnvelopeHasNoSources(t *testing.T) {
	t.Setenv("GO_JOB_OVERSIZE_THRESHOLD_BYTES", "10")

	store := &spillMockStorer{retID: 7}
	withSpillStore(t, store)

	payload := testPayload{Answer: "an answer long enough to exceed ten bytes", Count: 1}
	cr, spilled, err := spillIfOversize(context.Background(), "hunt_list", payload)
	require.NoError(t, err)
	require.True(t, spilled, "payload above threshold must spill")
	require.NotNil(t, cr)

	tc, ok := cr.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	assert.NotContains(t, tc.Text, `"sources"`, "non-job_search envelope must not carry a sources key")
}
