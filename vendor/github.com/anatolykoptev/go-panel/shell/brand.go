package shell

import (
	"github.com/a-h/templ"
)

// Brand is the optional product identity rendered in the sidebar header and on
// the default login page: the product's mark beside its name.
//
// The zero value is no brand: Layout renders the plain title <h1> exactly as it
// always has, and the login page renders no brand row — byte-identical output
// for every consumer that never sets it. Consumers opt in via
// resource.Config.Brand; the panel threads it here through ChromeState.
type Brand struct {
	// Mark is the product's mark (typically a small inline SVG). It renders at
	// 26×26 px inside .brand-mark. nil means no brand at all — a Name without a
	// Mark renders the plain title, because a wordmark alone is the default
	// the shell already had.
	Mark templ.Component

	// Name is the product name rendered beside the mark at 18 px / 600.
	// Empty falls back to the page title Layout was called with; on the login
	// page (which has no panel title) an empty Name renders the mark alone.
	Name string
}

// brandName returns the brand's display name, falling back to title.
func brandName(b Brand, title string) string {
	if b.Name != "" {
		return b.Name
	}
	return title
}
