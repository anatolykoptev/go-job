package jobserver

import (
	"context"
	"strings"
	"testing"
	"unicode"

	"github.com/anatolykoptev/go_job/internal/engine/jobs/applications"
	"github.com/anatolykoptev/go_job/internal/engine/jobs/connectors"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	if !tokens[connectors.GroupAll] {
		t.Errorf("sentinel group %q missing from platform description: %q", connectors.GroupAll, desc)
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

// TestJobSearchListedPlatformValues goes through the real server wiring
// (RegisterTools -> registerJobSearch -> ListTools) and asserts the advertised
// job_search `platform` description names every registered source. It goes RED
// when the InputSchema assignment in registerJobSearch is removed, which the
// helper-level tests above cannot see.
func TestJobSearchListedPlatformValues(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "go_job-test", Version: "test"}, nil)
	RegisterTools(srv, applications.New(nil, "", uuid.Nil))

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Run(ctx, serverTransport) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	result, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	var desc string
	for _, tool := range result.Tools {
		if tool.Name != "job_search" {
			continue
		}
		m, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Fatalf("job_search inputSchema is %T, want map", tool.InputSchema)
		}
		props, _ := m["properties"].(map[string]any)
		platform, _ := props["platform"].(map[string]any)
		desc, _ = platform["description"].(string)
	}
	if desc == "" {
		t.Fatal("job_search platform description missing from ListTools")
	}
	tokens := schemaTokens(desc)
	for _, src := range connectors.BuildDefaultRegistry().All() {
		if !tokens[src.Name()] {
			t.Errorf("registered source %q not advertised by job_search over MCP: %q", src.Name(), desc)
		}
	}
}
