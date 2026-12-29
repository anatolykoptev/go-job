package applications

import (
	"fmt"
	"strings"
)

// ResumeHeaderMarkdown stores three text fields. The theme supplies all layout.
// Each line starts with a bar so even an empty field or a row of backticks
// cannot close the block. Keep the double spaces around contact separators.
func ResumeHeaderMarkdown(name, headline, contacts string) string {
	return headerBlock(name, headline, contacts, false)
}

func headerBlock(name, headline, contacts string, originalLayout bool) string {
	lang := "resumeheader"
	if originalLayout {
		lang = "resumeheaderv1"
	}
	oneLine := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")
	return fmt.Sprintf("```%s\n|%s\n|%s\n|%s\n```\n", lang,
		oneLine.Replace(name), oneLine.Replace(headline), oneLine.Replace(contacts))
}

// NormalizeResumeHeader reads the two historical header layouts from saved
// Markdown. Only the three strings survive. Unknown blocks and the rest of
// the document go through the ordinary Markdown reader unchanged.
func NormalizeResumeHeader(md string) string {
	const opening = "```{=typst}"
	sep := "\n"
	if strings.HasPrefix(md, opening+"\r\n") {
		sep = "\r\n"
	}
	s, ok := strings.CutPrefix(md, opening+sep)
	if !ok {
		return md
	}
	block, rest, ok := strings.Cut(s, sep+"```")
	if !ok || (rest != "" && !strings.HasPrefix(rest, sep)) {
		return md
	}

	lines := strings.SplitN(block, sep, 10)
	// The original fixture had its divider below the name. Later documents
	// moved it below the contact line and added bottom spacing.
	const divider = `#line(length: 100%, stroke: rgb("#cbd5e1") + 0.7pt)`
	var role int
	switch {
	case len(lines) == 9 && lines[6] == "#v(1.8mm)" && lines[7] == divider && lines[8] == "#v(2.0mm)":
		role = 2
	case len(lines) == 8 && lines[1] == "#v(1.6mm)" && lines[2] == divider:
		role = 4
	default:
		return md
	}
	if lines[role-1] != "#v(2.4mm)" || lines[role+1] != "#linebreak()" || lines[role+2] != "#v(0.8mm)" {
		return md
	}

	name, nameOK := legacyField(lines[0], `#text(size: 26pt, weight: "bold", fill: rgb("#0f172a"), tracking: -0.4pt)[`)
	headline, roleOK := legacyField(lines[role], `#text(size: 11pt, weight: "semibold", fill: rgb("#1e293b"))[`)
	contacts, contactsOK := legacyField(lines[role+3], `#text(size: 10pt, fill: rgb("#64748b"))[`)
	if !nameOK || !roleOK || !contactsOK {
		return md
	}
	header := headerBlock(name, headline, strings.ReplaceAll(contacts, `\@`, "@"), role == 4)
	return strings.ReplaceAll(strings.TrimSuffix(header, "\n"), "\n", sep) + rest
}

func legacyField(line, prefix string) (string, bool) {
	value, ok := strings.CutPrefix(line, prefix)
	if !ok {
		return "", false
	}
	return strings.CutSuffix(value, "]")
}
