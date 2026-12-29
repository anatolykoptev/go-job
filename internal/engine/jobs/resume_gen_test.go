package jobs

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/anatolykoptev/go_job/internal/pdfrender"
)

// Pin the production assembly path, including field order, separators and
// empty lines. The PDF theme tests pin the matching layout and divider.
func TestAssembleResumeHeader(t *testing.T) {
	person := &PersonRecord{
		Name: "Sample Candidate", Location: "Berlin", Email: "user@example.invalid",
		Links: map[string]string{"github": "code.example.invalid", "linkedin": "profile.example.invalid"},
	}
	jd := jdRequirements{RoleTitle: "Staff Engineer", RequiredSkills: []string{"Go", "Storage"}}
	got := buildResumeMarkdownHeader(person, jd, []SkillRecord{{Name: "Go"}, {Name: "Storage"}})
	want := "```resumeheader\n|Sample Candidate\n|Staff Engineer  ·  Go  ·  Storage\n" +
		"|Berlin  ·  user@example.invalid  ·  code.example.invalid  ·  profile.example.invalid\n```\n"
	if got != want {
		t.Fatalf("header = %q, want %q", got, want)
	}

	person = &PersonRecord{Name: "Name\r\n```\n[sample]"}
	got = buildResumeMarkdownHeader(person, jdRequirements{RoleTitle: "```"}, nil)
	want = "```resumeheader\n|Name ``` [sample]\n|```\n|\n```\n"
	if got != want {
		t.Errorf("multiline or empty field changed the block shape: %q", got)
	}
}

func TestBuildResumeContacts(t *testing.T) {
	for _, tc := range []struct {
		location, email, github, linkedin, want string
	}{
		{"Berlin", "user@example.invalid", "Code", "Profile", "Berlin  ·  user@example.invalid  ·  Code  ·  Profile"},
		{"Berlin", "user@example.invalid", "", "", "Berlin  ·  user@example.invalid"},
		{"", "user@example.invalid", "", "", "user@example.invalid"},
		{"", "", "Code", "Profile", "Code  ·  Profile"},
		{"", "", "", "", ""},
	} {
		if got := buildResumeContacts(tc.location, tc.email, tc.github, tc.linkedin); got != tc.want {
			t.Errorf("contacts = %q, want %q", got, tc.want)
		}
	}
}

// TestBuildResumeHeadline pins the per-job headline: role title plus two or
// three specialisations joined with "  ·  ", no trailing punctuation.
func TestBuildResumeHeadline(t *testing.T) {
	t.Run("role plus specialisations", func(t *testing.T) {
		got := buildResumeHeadline("Staff Engineer", []string{"Go", "Storage", "Kubernetes", "Postgres"})
		want := "Staff Engineer  ·  Go  ·  Storage  ·  Kubernetes"
		if got != want {
			t.Fatalf("headline = %q, want %q (capped at three specialisations)", got, want)
		}
	})

	t.Run("no trailing punctuation", func(t *testing.T) {
		got := buildResumeHeadline("Staff Engineer", []string{"Go"})
		if strings.HasSuffix(got, ".") || strings.HasSuffix(got, ",") {
			t.Errorf("headline has trailing punctuation: %q", got)
		}
	})

	t.Run("role only when no specialisations", func(t *testing.T) {
		got := buildResumeHeadline("Staff Engineer", nil)
		if got != "Staff Engineer" {
			t.Fatalf("headline = %q, want %q", got, "Staff Engineer")
		}
	})
}

// TestMarkdownBodyShapeGuidance pins the prompt constraints that govern the
// LLM-produced body. The header is deterministic Go output; the body shape is
// enforced only by what the prompt says, so the guard IS the prose. Each
// assertion REDs when its directive is removed.
//
//   - M1: the #### subtitle line is collapsed into its ### line (the shipped
//     defect). Guard: the guidance requires a #### line per entry.
//   - M2: a ## Summary heading is reintroduced. Guard: the guidance forbids it
//     by name.
func TestMarkdownBodyShapeGuidance(t *testing.T) {
	// M1: the two-line entry structure with a #### subtitle.
	if !strings.Contains(markdownBodyShapeGuidance, "####") {
		t.Errorf("markdownBodyShapeGuidance does not mention the #### entry subtitle — the two-line " +
			"entry structure is unguarded, and collapsing the subtitle into the ### line is the shipped defect")
	}
	// M2: the no-##-Summary directive names the heading it forbids.
	if !strings.Contains(markdownBodyShapeGuidance, "## Summary") {
		t.Errorf("markdownBodyShapeGuidance no longer names \"## Summary\" — the prohibition on a " +
			"summary heading is gone, and reintroducing one is silent")
	}
	// The LLM must not produce the header — it is assembled in Go.
	if !strings.Contains(markdownBodyShapeGuidance, "header") {
		t.Errorf("markdownBodyShapeGuidance does not tell the LLM to omit the header — the header is " +
			"assembled in Go and an LLM-produced one would duplicate it")
	}
}

// TestResumeHeaderRendersThroughPDF verifies the Go-assembled header renders
// through the production pdfrender path and the #### entry subtitle lands on
// the page. The metadata colour itself is the theme's proven invariant
// (internal/pdfrender/reference_test.go TestEntrySubtitleRuleIsLive); this
// test confirms the approved header shape does not break rendering and the
// subtitle text is extracted from the PDF.
//
// Verify literal profile text, including punctuation interpreted by Typst.
func TestResumeHeaderRendersThroughPDF(t *testing.T) {
	for _, bin := range []string{"typst", "pandoc", "pdftotext"} {
		if _, err := exec.LookPath(bin); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("%s not on PATH in CI — preflight.yml must install it", bin)
			}
			t.Skipf("%s not on PATH — skipping render test (set CI=1 to make this fatal)", bin)
		}
	}

	header := buildResumeMarkdownHeader(
		&PersonRecord{Name: "Sample [Candidate]", Location: "Berlin", Email: "user@example.invalid"},
		jdRequirements{RoleTitle: "Staff Engineer #1", RequiredSkills: []string{"Go", "Storage"}},
		[]SkillRecord{{Name: "Go"}, {Name: "Storage"}},
	)

	body := "## Experience\n\n" +
		"### Staff Engineer, Example Systems · 2021–Present\n\n" +
		"#### Storage and scheduling for a six-service platform\n\n" +
		"- Cut a cache promotion path from 310 ms to 0.4 ms.\n"

	md := header + "\n" + body

	adapter := pdfrender.New()
	pdfBytes, err := adapter.PDF(context.Background(), md)
	if err != nil {
		t.Fatalf("PDF() returned error on the approved header shape: %v", err)
	}
	if len(pdfBytes) == 0 {
		t.Fatal("PDF() returned empty bytes")
	}

	// Extract text and confirm both the name (header) and the subtitle (the
	// #### line the theme styles as metadata) reached the page.
	text := pdfText(t, pdfBytes)
	for _, marker := range []string{"|Sample", "resumeheader", "#text(", "#set text(", "\\@"} {
		if strings.Contains(text, marker) {
			t.Errorf("unexpected header markup %q in PDF", marker)
		}
	}
	for _, want := range []string{"Sample [Candidate]", "Staff Engineer #1", "user@example.invalid", "Storage and scheduling"} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered PDF text lacks %q — the header or the #### subtitle did not land on the page", want)
		}
	}
}

// pdfText runs pdftotext on the PDF bytes and returns the extracted text.
func pdfText(t *testing.T, pdfBytes []byte) string {
	t.Helper()
	dir := t.TempDir()
	path := dir + "/out.pdf"
	if err := os.WriteFile(path, pdfBytes, 0o600); err != nil {
		t.Fatalf("write pdf: %v", err)
	}
	out, err := exec.Command("pdftotext", path, "-").Output()
	if err != nil {
		t.Fatalf("pdftotext: %v", err)
	}
	return string(out)
}
