// Package shell provides the admin page chrome for go-panel. A consumer rarely
// calls it directly: resource.Panel.RenderPage and the list/detail handlers wrap
// content in Layout for you. Start with resource.New and Panel.RenderPage; reach
// for this package for NavItem (Panel.AddNav), CachedBadge, ProfileConfig
// (Panel.SetProfile), the skin names (SkinGraphite, SkinIris) and ThemeRows.
//
// Layout (templ component) renders the full HTML document: head, inlined CSS
// (styles.templ), the collapsible sidebar (icon rail, foldable groups, live
// badges, profile block, theme toggle, settings link) and a content slot.
// Per-request chrome state (collapsed, theme, skin, profile, static base) travels
// in the context as ChromeState (ContextWithChrome). The content of an htmx
// fragment swap is rendered directly, without Layout.
//
// LoginPage and MFAPage (templ components) render the standalone sign-in and
// second-factor screens (no sidebar).
//
// StaticHandler serves the embedded assets (htmx.min.js, pm7.css, pm7.js,
// admin.js, and the iris skin fonts under fonts/) with 1-day Cache-Control;
// resource.New mounts it at {BasePath}/static/. No CDN, so it is safe for
// RU-audience deployments behind ТСПУ.
//
// SecurityHeaders sets the admin CSP (no inline scripts) and cache headers on
// every response.
//
// Assets ported from go-nerv/internal/admin/templates/layout.html + static/.
package shell
