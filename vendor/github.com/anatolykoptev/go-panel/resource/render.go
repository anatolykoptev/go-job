package resource

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/a-h/templ"
	"github.com/anatolykoptev/go-panel/auth"
	"github.com/anatolykoptev/go-panel/i18n"
	"github.com/anatolykoptev/go-panel/shell"
)

// RenderPage renders content inside the panel shell (chrome + sidebar with
// activeID marked active), setting the HTML content-type and the standard admin
// security headers (CSP, X-Frame-Options, Cache-Control — same as resource page
// handlers). For consumers mounting bespoke routes alongside the resource
// framework. activeID matches a nav item's ID (use AddNav to register the entry);
// pass "" for no active highlight.
//
// The sidebar is context-filtered (navItemsFor): role-gated and Visible-hidden
// items are excluded for the current session.
func (p *Panel) RenderPage(w http.ResponseWriter, r *http.Request, title, activeID string, content templ.Component) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	shell.SecurityHeaders(w)
	// Strings are also set here, not only by Handler: a consumer's own route
	// that calls RenderPage may never have passed through the panel's mux, and
	// its sidebar must not fall back to English.
	ctx := i18n.WithMerged(shell.ContextWithChrome(r.Context(), p.chromeStateFrom(r)), p.strings)
	return shell.Layout(title, p.navItemsFor(r.Context(), activeID), content).Render(ctx, w)
}

// chromeStateFrom reads per-request chrome state from cookies and the session,
// returning a ChromeState ready to thread into Layout via ContextWithChrome.
//
// Cookie contracts:
//   - "sb-c"="1"  → Collapsed=true
//   - "sb-g"=<url-encoded comma-separated names> → CollapsedGroups map
//   - "sb-t"="light"|"dark" → Theme (absent/unrecognised = dark, backward-compat)
//   - "sb-k"=<skin name> → Skin, picker panels only, and only an offered skin
//
// Encoding: the whole sb-g value is URL-encoded (encodeURIComponent on the
// joined string); the server URL-unescapes before splitting on ','. Group names
// must not contain literal commas — see matching note in admin.js readGroups.
//
// Profile: populated from p.profileCfg (static defaults set by SetProfile) with
// Name and Role overlaid per-request from auth.SessionFrom when they are blank.
// For HMACAuth consumers, SessionFrom returns false → Profile stays zero →
// Layout renders the bare Logout footer (backward-compat).
//
// Lives in the resource layer (not shell) so shell stays net/http-free.
func (p *Panel) chromeStateFrom(r *http.Request) shell.ChromeState {
	var state shell.ChromeState
	if c, err := r.Cookie(shell.SidebarCookie); err == nil && c.Value == "1" {
		state.Collapsed = true
	}
	state.Theme = themeFromCookie(r)
	state.Skin = p.skinFor(r)
	state.DefaultTheme = p.defTheme
	state.Skins = p.offered
	state.StaticBase = p.basePath + "/static"
	state.CollapsedGroups = collapsedGroupsFromCookie(r)
	state.Profile = p.profileFor(r)
	if p.settings != nil {
		// The single-user sidebar's item follows the same URL the gear does, so a
		// consumer's own ProfileConfig.SettingsURL wins there too.
		state.SettingsLink = state.Profile.SettingsURL
		state.SettingsActive = p.settingsActive(r)
	}
	state.Brand = p.brand
	return state
}

// themeFromCookie reads sb-t and accepts ONLY a recognised value; anything else
// — absent, empty, garbage — returns "", which themeClass renders as dark.
//
// This is the load-bearing backward-compat invariant, and it is deliberately
// the ONLY place a cookie value becomes a Theme: three downstream admins pick
// this library up on a version bump without asking for a light theme, and none
// of them may change appearance until an operator clicks the toggle.
//
// Note this is not the last line of defence — themeClass is total, so an
// unrecognised value reaching ChromeState by any other route still renders
// dark. That redundancy is intentional: this gate stops junk being STORED,
// themeClass stops it being RENDERED, and they fail independently.
func themeFromCookie(r *http.Request) string {
	c, err := r.Cookie(shell.ThemeCookie)
	if err != nil {
		return ""
	}
	if c.Value == shell.ThemeLight || c.Value == shell.ThemeDark {
		return c.Value
	}
	return ""
}

// skinFor is the skin this request renders: the operator's sb-k cookie when the
// picker is on and the value is EXACTLY one of the offered skins, else the
// panel's Config.Skin. It is the only place a cookie value becomes a skin, and
// the cookie is compared against the offered list rather than parsed, so the
// returned string is always one the registry (not the request) produced. An
// operator's cookie naming a registered-but-not-offered skin, or garbage, is
// ignored like an absent one.
func (p *Panel) skinFor(r *http.Request) string {
	if !p.picker() {
		return p.skin
	}
	if c, err := r.Cookie(shell.SkinCookie); err == nil {
		for _, s := range p.offered {
			if s.Name == c.Value {
				return s.Name
			}
		}
	}
	return p.skin
}

// collapsedGroupsFromCookie reads sb-g: the whole value is URL-encoded
// (encodeURIComponent over the joined string), so it is unescaped before the
// split on ','. Group names must therefore not contain a literal comma — see
// the matching note in admin.js readGroups.
//
// A decode failure falls back to the verbatim value rather than dropping the
// state: a mangled cookie should cost the operator one wrong group, not every
// group they had collapsed. Returns nil when nothing is collapsed, which is the
// zero value Layout already handles.
func collapsedGroupsFromCookie(r *http.Request) map[string]bool {
	c, err := r.Cookie(shell.GroupsCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	raw, decErr := url.QueryUnescape(c.Value)
	if decErr != nil {
		raw = c.Value // use verbatim if decode fails
	}
	var out map[string]bool
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if out == nil {
			out = make(map[string]bool)
		}
		out[name] = true
	}
	return out
}

// profileFor starts from the static defaults SetProfile supplied and overlays
// the live session's Name/Role when they are blank. For HMACAuth consumers
// SessionFrom returns false, the profile stays zero, and Layout renders the
// bare Logout footer — the backward-compatible path.
func (p *Panel) profileFor(r *http.Request) shell.ProfileConfig {
	prof := p.profileCfg
	if prof.SettingsURL == "" {
		prof.SettingsURL = p.settingsURL // "" unless MountSettings set it
	}
	s, ok := auth.SessionFrom(r.Context())
	if !ok {
		return prof
	}
	if prof.Name == "" {
		prof.Name = p.displayName(r.Context(), s.UserID)
	}
	if prof.Role == "" {
		prof.Role = s.Role
	}
	return prof
}

// displayName is the sidebar name for userID: Config.ProfileName's answer, or
// the raw id when it is unset, returns empty, or panics.
//
// The recover is deliberate and narrow. ProfileName is consumer code that runs
// inside every full-page render, typically a store lookup; a nil dereference
// there would turn "the operator's name is not shown" into "no admin page
// loads at all". The panic is logged, so it is not silent, and the page falls
// back to the id — what it showed before ProfileName existed.
func (p *Panel) displayName(ctx context.Context, userID string) (name string) {
	if p.profileName == nil {
		return userID
	}
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(ctx, "resource: Config.ProfileName panicked; showing the user id", "panic", rec)
			name = userID
		}
	}()
	if n := p.profileName(ctx, userID); n != "" {
		return n
	}
	return userID
}

// RenderPageHTML is RenderPage for callers holding already-rendered,
// ALREADY-ESCAPED HTML (e.g. produced via html/template). The string is
// wrapped with templ.Raw and emitted verbatim - the caller is responsible for
// escaping.
//
// SECURITY: templ.Raw bypasses templ's context-aware auto-escaping. Never pass
// unescaped user-controlled or database-sourced strings to this function; doing
// so introduces XSS. Only pass strings produced by html/template execution or
// other provably safe HTML renderers.
func (p *Panel) RenderPageHTML(w http.ResponseWriter, r *http.Request, title, activeID, htmlContent string) error {
	return p.RenderPage(w, r, title, activeID, templ.Raw(htmlContent))
}

// RenderError renders content inside the panel shell (title+nav+content via
// shell.Layout) into an internal buffer, and writes it to w in ONE shot only
// once rendering has fully succeeded — so a render failure can never leak a
// partial body ahead of the error response. On failure it logs server-side
// (label identifies which page failed; err is never included in the client
// response, only in the log) and writes message as the client-facing 500
// body; on success it sets the HTML content-type and writes the buffered
// bytes.
//
// This is the extraction of go-grad's cabinet/overview.go renderLayoutPage
// (buffer-then-write, no partial write on a Render error), generalized for
// any go-panel consumer. nav is a caller-supplied parameter — exactly how
// go-grad computes it today, via its own closure — RenderError does not call
// navItemsFor or otherwise substitute its own nav computation, so a future
// PR can replace go-grad's renderLayoutPage with a direct call to
// RenderError, passing the same title/nav/content/label and its own
// (currently Russian) message string verbatim.
func (p *Panel) RenderError(ctx context.Context, w http.ResponseWriter, title string, nav []shell.NavItem, content templ.Component, label, message string) {
	var buf bytes.Buffer
	if err := shell.Layout(title, nav, content).Render(i18n.WithMerged(p.chromeSkinned(ctx), p.strings), &buf); err != nil {
		slog.ErrorContext(ctx, "resource: render failed", "label", label, "err", err)
		http.Error(w, message, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

// chromeSkinned makes sure a context handed to RenderError (which has no
// request to read cookies from) still renders in the panel's skin: when the
// caller's chrome state names no skin/default theme the panel's own are filled
// in, everything else the caller set is kept. The panel Brand is filled the
// same way. A graphite, brand-less panel returns ctx as is.
func (p *Panel) chromeSkinned(ctx context.Context) context.Context {
	st := shell.ChromeFromContext(ctx)
	if st.Brand.Mark == nil && p.brand.Mark != nil {
		st.Brand = p.brand
		ctx = shell.ContextWithChrome(ctx, st)
	}
	if !p.skinned() && p.defTheme == "" {
		return ctx
	}
	if st.Skin == "" {
		st.Skin = p.skin
	}
	if st.DefaultTheme == "" {
		st.DefaultTheme = p.defTheme
	}
	if st.StaticBase == "" {
		st.StaticBase = p.basePath + "/static"
	}
	return shell.ContextWithChrome(ctx, st)
}
