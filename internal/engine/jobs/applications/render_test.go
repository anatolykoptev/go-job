package applications_test

// render_test.go — F1 ATS ligature golden test.
//
// Fitness function F1: render a fixture resume via the Typst pipeline and
// assert that pdftotext extracts the ASCII ligature words without ligature
// codepoints (U+FB00–FB06). This guards the load-bearing ATS extraction
// invariant from R1: "Typst emits a ligature glyph WITHOUT a clean ToUnicode
// map → ATS can't extract 'Staﬀ'".
//
// Skips cleanly when typst, pandoc, or pdftotext are absent — never blocks the
// slim public build. Runs in PDF-enabled CI (WITH_PDF=true).
//
// The trusted resume theme owns the ligature settings. This checks the
// extracted text for the installed fonts. The theme test separately verifies
// that the final override is present even when a font maps ligatures to ASCII.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/anatolykoptev/go_job/internal/engine/jobs/applications"
	"github.com/anatolykoptev/go_job/internal/pdfrender"
)

// Saved resumes have used both divider positions. The parser only recovers
// strings, even if a field contains punctuation that used to be Typst markup.
func TestSavedResumeHeader(t *testing.T) {
	data, err := os.ReadFile("../../../pdfrender/testdata/resume-reference.md")
	if err != nil {
		t.Fatal(err)
	}
	ref := string(data)
	lines := strings.SplitN(ref, "\n", 11)
	if len(lines) != 11 {
		t.Fatal("incomplete saved header fixture")
	}
	latest := strings.Join([]string{
		lines[0], lines[1], lines[4], lines[5], lines[6], lines[7], lines[8],
		"#v(1.8mm)", lines[3], "#v(2.0mm)", lines[9], lines[10],
	}, "\n")
	fields := "|Jordan Avery\n" +
		"|Platform Engineer  ·  Storage, Scheduling, Go\n" +
		"|Portland, OR  ·  jordan@example.invalid  ·  github.com/example  ·  linkedin.com/in/example\n" +
		"```\n" + lines[10]
	if applications.NormalizeResumeHeader(ref) != "```resumeheaderv1\n"+fields {
		t.Fatal("original saved fields, layout or document body changed")
	}
	want := "```resumeheader\n" + fields
	for _, sep := range []string{"\n", "\r\n"} {
		doc := strings.ReplaceAll(latest, "\n", sep)
		expected := strings.ReplaceAll(want, "\n", sep)
		if got := applications.NormalizeResumeHeader(doc); got != expected || applications.NormalizeResumeHeader(got) != got {
			t.Errorf("saved fields, layout or document body changed with separator %q", sep)
		}
	}
	for _, doc := range []string{
		applications.ResumeHeaderMarkdown("Sample", "```", ""),
		"plain Markdown", "Preface\n\n" + ref, "```{=typst}\nExample\n```",
		strings.Replace(latest, "#v(1.8mm)", "Extra line", 1),
		strings.Replace(ref, "#linebreak()", "", 1),
		strings.Replace(ref, "#v(2.4mm)", "#v(1mm)", 1),
		strings.Replace(ref, "#v(0.8mm)", "#v(1mm)", 1),
		strings.Replace(ref, "size: 11pt", "size: 12pt", 1),
		strings.Replace(ref, "size: 10pt", "size: 12pt", 1),
		strings.Replace(ref, "tracking: -0.4pt", "other formatting", 1),
		strings.Replace(ref, "\n```\n", "\n```suffix\n", 1),
	} {
		if applications.NormalizeResumeHeader(doc) != doc {
			t.Error("a document without a legacy header was rewritten")
		}
	}
}

// ligatureFixtureMD is a minimal resume snippet that triggers ff/fi/fl/ffi/ffl
// ligature substitution in typical sans-serif fonts.
const ligatureFixtureMD = `# John Staff

## Experience

**Staff Engineer** — Efficiency Corp (2022–present)

Led workflow automation initiatives across affiliate partners.
Delivered a profitable self-sufficiency programme in three offices.

## Skills

- Efficient code review practices
- Workflow orchestration
- Staff development and affiliation
`

// TestF1_ATSLigatureExtraction renders the fixture via the Typst adapter and
// asserts pdftotext output is free of ligature codepoints U+FB00–FB06.
func TestF1_ATSLigatureExtraction(t *testing.T) {
	// Skip when required binaries are absent.
	for _, bin := range []string{"typst", "pandoc", "pdftotext"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("skipping F1: %s not on PATH (install typst+pandoc+pdftotext for PDF-enabled CI)", bin)
		}
	}

	adapter := pdfrender.New()
	pdf, err := adapter.PDF(context.Background(), ligatureFixtureMD)
	if err != nil {
		t.Fatalf("adapter.PDF: %v", err)
	}
	if len(pdf) == 0 {
		t.Fatal("adapter.PDF returned empty bytes")
	}

	// Extract text via pdftotext (poppler).
	extracted := extractTextFromPDF(t, pdf)

	// Assert the fixture words are present in ASCII form.
	for _, word := range []string{"Staff", "Efficiency", "workflow", "affiliate"} {
		if !strings.Contains(extracted, word) {
			t.Errorf("pdftotext output missing expected word %q (ligature corruption?)", word)
		}
	}

	// Assert no ligature codepoints U+FB00–FB06.
	var ligatureRunes []rune
	for _, r := range extracted {
		if r >= 0xFB00 && r <= 0xFB06 {
			ligatureRunes = append(ligatureRunes, r)
		}
	}
	if len(ligatureRunes) != 0 {
		t.Errorf("pdftotext extracted %d ligature codepoint(s): %q — "+
			"add #set text(features: (liga: 0)) to the Typst preamble",
			len(ligatureRunes), string(ligatureRunes))
		for _, r := range ligatureRunes {
			t.Logf("  U+%04X %s", r, fmt.Sprintf("%c", r))
		}
	}
}

// extractTextFromPDF writes pdf to a temp file, runs pdftotext, and returns the output.
func extractTextFromPDF(t *testing.T, pdf []byte) string {
	t.Helper()
	dir := t.TempDir()
	pdfPath := dir + "/test.pdf"
	if err := os.WriteFile(pdfPath, pdf, 0o600); err != nil {
		t.Fatalf("write temp pdf: %v", err)
	}
	var out bytes.Buffer
	ctx := context.Background()
	cmd := exec.CommandContext(ctx, "pdftotext", pdfPath, "-") //nolint:gosec // test only, controlled paths
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("pdftotext: %v", err)
	}
	return out.String()
}
