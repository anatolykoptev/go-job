package jobserver

import (
	"strings"
	"testing"
	"unicode"

	"github.com/anatolykoptev/go_job/internal/engine/jobs/connectors"
)

// schemaTokens splits a schema description into lowercase alphanumeric tokens
// so a value is matched as a whole word, never as a substring of another word.
func schemaTokens(text string) map[string]bool {
	tokens := make(map[string]bool)
	for _, tok := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		tokens[tok] = true
	}
	return tokens
}

// TestPlatformDescriptionCoversRegistry derives the expectation from the real
// registry — never a hand-copied list — and asserts every registered source
// Name() and every group any source returns from Groups() (plus the `all`
// sentinel) appears in the shipped platform description of job_search. A new
// connector registered in BuildDefaultRegistry without appearing in the
// documented platform values turns this test RED.
func TestPlatformDescriptionCoversRegistry(t *testing.T) {
	reg := connectors.BuildDefaultRegistry()
	desc := platformDescription(reg)
	tokens := schemaTokens(desc)

	for _, src := range reg.All() {
		if !tokens[src.Name()] {
			t.Errorf("registered source %q missing from platform description: %q", src.Name(), desc)
		}
		for _, g := range src.Groups() {
			if !tokens[g] {
				t.Errorf("group %q (of source %q) missing from platform description: %q", g, src.Name(), desc)
			}
		}
	}
	if !tokens["all"] {
		t.Errorf("sentinel group %q missing from platform description: %q", "all", desc)
	}
}

// TestJobSearchInputSchemaPlatformDescription asserts the amendment survives
// the schema-inference path: the InputSchema handed to mcp.AddTool carries the
// generated description on properties.platform, and nothing else is dropped.
func TestJobSearchInputSchemaPlatformDescription(t *testing.T) {
	reg := connectors.BuildDefaultRegistry()
	schema := jobSearchInputSchema(reg)
	if schema.Type != "object" {
		t.Fatalf("input schema type = %q, want object", schema.Type)
	}
	prop, ok := schema.Properties["platform"]
	if !ok || prop == nil {
		t.Fatal("platform property missing from jobSearchInputSchema")
	}
	if prop.Description != platformDescription(reg) {
		t.Errorf("platform description = %q, want generated %q", prop.Description, platformDescription(reg))
	}
	if _, ok := schema.Properties["query"]; !ok {
		t.Error("query property missing — inference result must be passed through unmodified")
	}
}
