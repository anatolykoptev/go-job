package jobserver

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/anatolykoptev/go_job/internal/engine"
	"github.com/anatolykoptev/go_job/internal/engine/jobs/connectors"
	"github.com/google/jsonschema-go/jsonschema"
)

// platformGroupHints carries the short human hint shown next to each group
// name in the generated platform description. This is data, not the list of
// accepted values: the accepted values themselves are derived from the
// registry in platformDescription, never written by hand. A group with no
// hint is listed bare.
//
//nolint:gochecknoglobals // static hint data, keyed by group name
var platformGroupHints = map[string]string{
	connectors.GroupAll: "default: fan out over every non-opt-in source",
	"ats":               "applicant-tracking-system boards",
	"startup":           "startup sources",
	"remote":            "remote-first boards",
	"un":                "UN-system sources, opt-in",
}

// platformDescription builds the description of the job_search `platform`
// property from the real connector registry: every registered source Name(),
// plus every distinct group any source returns from Groups(), plus the `all`
// sentinel. Because the text is generated here, a new source cannot be
// registered without appearing in the tool schema.
func platformDescription(reg *connectors.Registry) string {
	var names, groups []string
	seenGroups := make(map[string]bool)
	for _, src := range reg.All() {
		names = append(names, src.Name())
		for _, g := range src.Groups() {
			if !seenGroups[g] {
				seenGroups[g] = true
				groups = append(groups, g)
			}
		}
	}
	if !seenGroups[connectors.GroupAll] {
		groups = append(groups, connectors.GroupAll)
	}
	groupParts := make([]string, 0, len(groups))
	for _, g := range groups {
		if hint, ok := platformGroupHints[g]; ok {
			groupParts = append(groupParts, fmt.Sprintf("%s (%s)", g, hint))
		} else {
			groupParts = append(groupParts, g)
		}
	}
	return "Source filter: a source name or group. Sources: " + strings.Join(names, ", ") +
		". Groups: " + strings.Join(groupParts, ", ") + "."
}

// jobSearchInputSchema returns the input schema for job_search. It is the
// schema the MCP go-sdk would infer from engine.JobSearchInput, with exactly
// one amendment: properties.platform.description is generated from the
// connector registry so the documented values can never drift from the
// registered sources. Nothing else of the schema is hand-written.
func jobSearchInputSchema(reg *connectors.Registry) *jsonschema.Schema {
	schema, err := jsonschema.ForType(reflect.TypeFor[engine.JobSearchInput](), &jsonschema.ForOptions{})
	if err != nil {
		panic(fmt.Sprintf("job_search: infer input schema: %v", err))
	}
	prop, ok := schema.Properties["platform"]
	if !ok || prop == nil {
		panic("job_search: platform property missing from inferred JobSearchInput schema")
	}
	prop.Description = platformDescription(reg)
	return schema
}
