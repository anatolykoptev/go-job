// Package render holds the small htmx and markdown helpers around a go-panel page.
//
// Start with IsHTMX(r): it reports whether the request came from htmx
// (HX-Request: true). Fragment(w, r, c) writes a templ component alone, as an
// HTML fragment (it sets the Content-Type and does not check IsHTMX; the caller
// branches). Markdown converts markdown to safe HTML via goldmark (GFM, heading
// demotion, no XSS).
//
// A full page is NOT built here: for a page that is not a list, call
// resource.Panel.RenderPage, which wraps the content in the shell (sidebar, theme,
// security headers). The framework's own lists use this package's rules for you:
// a list URL answers the full page, the same URL from htmx answers the fragment,
// and the history entry is pushed with an HX-Push-Url header (see DESIGN.md,
// "Navigation, fragments and the Back button"). An htmx POST that must navigate
// answers with an HX-Redirect header, a plain POST with a 303.
//
// Ported from oxpulse-admin handler.go and go-nerv/internal/admin/markdown.go.
package render
