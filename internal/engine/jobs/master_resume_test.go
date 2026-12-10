package jobs

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestCheckResumeTruncation_NoTruncation verifies that short text is not flagged.
func TestCheckResumeTruncation_NoTruncation(t *testing.T) {
	text := strings.Repeat("a", 100)
	truncated, origLen := checkResumeTruncation(text, 12000)
	if truncated {
		t.Errorf("expected no truncation for 100-rune text, got truncated=true")
	}
	if origLen != 100 {
		t.Errorf("expected origLen=100, got %d", origLen)
	}
}

// TestCheckResumeTruncation_ExactLimit verifies text at the limit is not flagged.
func TestCheckResumeTruncation_ExactLimit(t *testing.T) {
	text := strings.Repeat("b", 12000)
	truncated, origLen := checkResumeTruncation(text, 12000)
	if truncated {
		t.Errorf("expected no truncation at exactly 12000 runes, got truncated=true")
	}
	if origLen != 12000 {
		t.Errorf("expected origLen=12000, got %d", origLen)
	}
}

// TestCheckResumeTruncation_OverLimit verifies that long text is flagged.
func TestCheckResumeTruncation_OverLimit(t *testing.T) {
	text := strings.Repeat("x", 20000)
	truncated, origLen := checkResumeTruncation(text, 12000)
	if !truncated {
		t.Errorf("expected truncation=true for 20000-rune text, got false")
	}
	if origLen != 20000 {
		t.Errorf("expected origLen=20000, got %d", origLen)
	}
}

// TestCheckResumeTruncation_MultibyteSafe verifies rune counting for multibyte (Cyrillic) text.
func TestCheckResumeTruncation_MultibyteSafe(t *testing.T) {
	// Each Cyrillic rune is 2 bytes — 20000 runes = 40000 bytes.
	text := strings.Repeat("я", 20000)
	truncated, origLen := checkResumeTruncation(text, 12000)
	if !truncated {
		t.Errorf("expected truncation=true for 20000-rune Cyrillic text, got false")
	}
	if origLen != 20000 {
		t.Errorf("expected origLen=20000 runes, got %d", origLen)
	}
}

// TestTruncateForParse_SmallWindow verifies the parse-window cut with a small
// limit on multibyte text: the cut length is counted in runes, not bytes.
func TestTruncateForParse_SmallWindow(t *testing.T) {
	// 20000 Cyrillic runes = 40000 bytes; a byte-wise cut would corrupt runes.
	text := strings.Repeat("я", 20000)
	cut, truncated, origLen := truncateForParse(text, 10)
	if !truncated {
		t.Errorf("expected truncated=true for 20000-rune text at limit 10")
	}
	if origLen != 20000 {
		t.Errorf("expected origLen=20000, got %d", origLen)
	}
	if n := utf8.RuneCountInString(cut); n != 10 {
		t.Errorf("expected cut length 10 runes, got %d", n)
	}
	if !utf8.ValidString(cut) {
		t.Errorf("cut is not valid UTF-8")
	}
}

// TestTruncateForParse_ExactLimit verifies text exactly at the limit is not cut.
func TestTruncateForParse_ExactLimit(t *testing.T) {
	text := strings.Repeat("b", 10)
	cut, truncated, origLen := truncateForParse(text, 10)
	if truncated {
		t.Errorf("expected truncated=false at exactly the limit")
	}
	if origLen != 10 {
		t.Errorf("expected origLen=10, got %d", origLen)
	}
	if cut != text {
		t.Errorf("expected the text unchanged at exactly the limit")
	}
}

// TestTruncationWarning_NamesTheWindow verifies the warning names the actual
// window it is given and never falls back to a hard-coded parse window.
// Mutation: if truncationWarning formats the literal 12000 instead of its `to`
// parameter this test fails.
func TestTruncationWarning_NamesTheWindow(t *testing.T) {
	w := truncationWarning(9999, 5000)
	if !strings.Contains(w, "9999") {
		t.Errorf("warning must name the from value 9999, got: %q", w)
	}
	if !strings.Contains(w, "5000") {
		t.Errorf("warning must name the to value 5000, got: %q", w)
	}
	if strings.Contains(w, "12000") {
		t.Errorf("warning must not contain the hard-coded 12000, got: %q", w)
	}
}
