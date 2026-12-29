package resource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a-h/templ"
	"github.com/anatolykoptev/go-panel/auth"
	"github.com/anatolykoptev/go-panel/components"
	"github.com/anatolykoptev/go-panel/i18n"
	"github.com/anatolykoptev/go-panel/shell"
)

// Sub-navigation groups of the settings area.
const (
	// SettingsGroupPersonal holds the built-in pages about the signed-in
	// operator (Profile, Security, Appearance).
	SettingsGroupPersonal = "personal"
	// SettingsGroupWorkspace holds the pages a consumer contributes. It is the
	// default group of a SettingsPage.
	SettingsGroupWorkspace = "workspace"
)

const (
	settingsPath       = "settings"
	settingsPasswordID = "security/password"
	settingsSessionsID = "security/sessions"
	securityPageID     = "security"
	maxSettingsForm    = 4096
	// Defaults for the change-password throttle: 5 attempts per account per 15
	// minutes. Wrong-password guessing needs a live session, so this is a second
	// line behind it, not the login throttle.
	defaultPasswordAttempts = 5
	defaultPasswordWindow   = 15 * time.Minute
)

var settingsIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// SettingsPage is one sub-page of the settings area, reachable at
// {BasePath}/settings/{ID}/ and listed in the left sub-navigation.
type SettingsPage struct {
	// ID is the URL segment: lower-case letters, digits, '-' and '_'. Must not
	// collide with a built-in page (profile, security, appearance).
	ID string
	// Group is SettingsGroupPersonal or SettingsGroupWorkspace (the default).
	Group string
	// Title is the nav label and the page heading.
	Title string
	// Subtitle is an optional muted line under the heading.
	Subtitle string
	// RequiredRole gates the page and its nav link exactly like
	// Resource.RequiredRole ("" = any signed-in operator).
	RequiredRole string
	// URL makes the page an entry for a page the consumer serves at its own
	// route (a path under the panel, "/admin/queue/"): the sub-navigation links
	// there, no {base}/settings/<ID>/ route exists, and Body/BodyFunc must be nil.
	// RequiredRole still hides the link; the route keeps its own gate, because
	// hiding a link is never the gate. Render the page's body inside the frame
	// with Panel.RenderSettings(w, r, ID, ...), or point a Resource at it with
	// Resource.SettingsPage.
	URL string
	// Badge is a count pip on the sub-navigation entry (and the same contract as
	// NavItem.Badge: "" shows nothing; wrap a database count in shell.CachedBadge).
	Badge func(ctx context.Context) string
	// Body is the page content: build it from the components primitives
	// (SettingsSectionView, SettingsRow, SwitchView). It is rendered with the
	// request's context, so shell.ThemeRows and i18n.From work inside it.
	Body templ.Component
	// BodyFunc is Body for a page whose content depends on the request (a list
	// read from a store). When set it wins over Body. One of the two is required, unless URL is set.
	BodyFunc func(r *http.Request) templ.Component
	// A page that writes needs its own POST routes: mount them with
	// Panel.MountAction, which applies the guard, the role and CSRF.
}

// SettingsConfig configures MountSettings.
type SettingsConfig struct {
	// Disabled opts the panel out of the settings area (and its gear): no route,
	// no sidebar link. The area is on by default. Every other field is ignored
	// when Disabled is set.
	Disabled bool
	// Store enables the account-backed rows: the e-mail on Profile and the
	// change-password form on Security. nil leaves them out. It must be the
	// store the authenticator uses, and the authenticator must be
	// *auth.BcryptTOTPAuth (HMACAuth has no per-operator identity).
	Store auth.AccountStore
	// Pages are the consumer's sub-pages, listed after the built-in ones.
	Pages []SettingsPage
	// RateLimiter throttles change-password attempts per account. nil =
	// an in-process auth.MemoryLimiter.
	RateLimiter auth.RateLimiter
	// PasswordRate is the throttle's rule. Zero = 5 attempts per 15 minutes.
	PasswordRate auth.RateRule
}

// sessionRefresher is implemented by *auth.BcryptTOTPAuth: re-issue the
// caller's session from the epoch a conditional stamp returned.
type sessionRefresher interface {
	RefreshSession(w http.ResponseWriter, r *http.Request, epoch time.Time) error
}

type settingsEntry struct {
	SettingsPage
	// title overrides Title with a localised one for built-in pages.
	title func(Strings) string
	// subtitle likewise.
	subtitle func(Strings) string
	// visible reports whether the page exists for this request. Built-ins use it
	// for their prerequisites; consumer pages for their RequiredRole.
	visible func(a *settingsArea, r *http.Request, acct *auth.Account) bool
	body    func(a *settingsArea, r *http.Request, acct *auth.Account, f settingsFlash) templ.Component
}

type settingsArea struct {
	panel *Panel
	store auth.AccountStore
	// epoch is the store when it implements auth.EpochStore. nil hides the
	// password change and sign-out-everywhere (they fail closed, never fall
	// back to an unconditional write).
	epoch auth.EpochAccountStore
	// attempts serialises gate -> verify -> record per account on the
	// BlockedChecker path, so a burst cannot all pass the gate before the first
	// failure is recorded.
	attempts keyedMutex
	pages    []settingsEntry
	// writesMounted is set once the built-in POST routes are mounted (they need
	// an EpochStore, which a later MountSettings may supply).
	writesMounted bool
	seen          map[string]bool // page IDs in use, built-in and consumer
	limiter       auth.RateLimiter
	rate          auth.RateRule
	url           string // {base}/settings/
}

// MountSettings configures the settings area: {BasePath}/settings redirects to
// the first page you may see, and each page is {BasePath}/settings/{id}/ with a
// left sub-navigation (a scrolling row at phone width). Built-in pages,
// «Личные»:
//
//   - profile: name, e-mail, role, sign out. Needs a per-operator session.
//   - security: change password and «sign out on other devices» (both need
//     cfg.Store to implement auth.EpochStore, as PgxAccountStore does; a store
//     that does not gets neither row, by design) and the two-factor status with a
//     link into MountTOTPEnrollment's routes (needs that mounted).
//   - appearance: the skin choice (Config.Skins, two or more) and light / dark.
//
// then cfg.Pages in their group. A page whose prerequisites are missing does not
// exist (404, no nav link). Any signed-in operator may open the area; every
// built-in page is about the operator's own account.
//
// THE AREA IS ON BY DEFAULT. A panel mounts it for you at the first Handler()
// call (or at the first AddSettingsPage), with the authenticator's own account
// store when it exposes one (*auth.BcryptTOTPAuth). Call MountSettings only to
// add Pages, to pass a RateLimiter, or to opt out with Disabled: true. It may be
// called any number of times before Handler(): later calls EXTEND the area
// (pages are appended, a Store fills in one the area did not have) and never
// double-mount it.
//
// The area also points the sidebar's Settings gear at itself
// (ProfileConfig.SettingsURL when the consumer left it empty).
//
// A consumer page's POST routes are mounted with MountSettingsAction, which
// gives them the page's RequiredRole, the guard and CSRF.
//
// Panics (setup time, fail-closed) on a Store with no usable CSRFKey, an invalid
// or duplicate page ID, a page without Body (and no URL), a path collision with
// a Resource or MountPage, a page with a RequiredRole when the authenticator
// does not implement RoleAuthenticator, and Disabled after the area is mounted.
func (p *Panel) MountSettings(cfg SettingsConfig) {
	if cfg.Disabled {
		if p.settings != nil {
			panic("resource: MountSettings(Disabled) after the settings area was mounted: opt out before any page is added")
		}
		p.settingsOff = true
		return
	}
	p.settingsOff = false // an explicit mount after an opt-out is the later, deliberate word
	if p.settings != nil {
		p.settings.extend(cfg)
		return
	}
	p.mountSettings(cfg)
}

// AddSettingsPage adds one page to the settings area, mounting the DEFAULT area
// (the authenticator's own store, no custom limiter) first when nothing has. It
// is for code that registers pages one at a time and does not own the area's
// config; a MountSettings call after it still extends the area.
func (p *Panel) AddSettingsPage(pg SettingsPage) {
	p.mountDefaultSettings()
	if p.settings == nil {
		panic("resource.AddSettingsPage: the settings area is not mounted (MountSettings(Disabled) was called, or its path is taken)")
	}
	p.settings.extend(SettingsConfig{Pages: []SettingsPage{pg}})
}

// mountSettings is the first mount: it builds the area, its built-in pages and
// routes.
func (p *Panel) mountSettings(cfg SettingsConfig) {
	a := &settingsArea{panel: p, limiter: cfg.RateLimiter, rate: cfg.PasswordRate, url: p.basePath + "/" + settingsPath + "/", seen: map[string]bool{}}
	a.setStore(cfg.Store)
	if a.limiter == nil {
		a.limiter = auth.NewMemoryLimiter()
	}
	if a.rate.Limit <= 0 || a.rate.Window <= 0 {
		a.rate = auth.RateRule{Limit: defaultPasswordAttempts, Window: defaultPasswordWindow}
	}
	a.pages = builtinSettingsPages()
	for _, e := range a.pages {
		a.seen[e.ID] = true
	}
	entries := a.consumerEntries(cfg.Pages)
	a.pages = append(a.pages, entries...)
	p.settings = a

	// Routes. MountPage records the paths, so a later resource or page with the
	// same suffix is caught by its own collision check.
	root := func(w http.ResponseWriter, r *http.Request) { a.redirectToFirst(w, r) }
	p.MountPage(PageSpec{Path: settingsPath, Aliases: []string{settingsPath}, Handler: root})
	for _, e := range a.pages {
		a.mountEntry(e)
	}
	a.mountWrites()
	if p.profileCfg.SettingsURL == "" {
		p.settingsURL = a.url
	}
}

// extend folds a later MountSettings call into the mounted area.
func (a *settingsArea) extend(cfg SettingsConfig) {
	if a.panel.finalized {
		panic("resource: MountSettings / AddSettingsPage called after Handler() — the settings area must be configured before the mux is finalized")
	}
	if cfg.Store != nil {
		if a.store == nil {
			a.setStore(cfg.Store)
			a.mountWrites()
		} else {
			slog.Warn("resource: MountSettings called again with a Store; keeping the first one")
		}
	}
	if cfg.RateLimiter != nil {
		a.limiter = cfg.RateLimiter
	}
	if cfg.PasswordRate.Limit > 0 && cfg.PasswordRate.Window > 0 {
		a.rate = cfg.PasswordRate
	}
	for _, e := range a.consumerEntries(cfg.Pages) {
		a.pages = append(a.pages, e)
		a.mountEntry(e)
	}
}

// setStore wires the account store and the capabilities derived from it.
func (a *settingsArea) setStore(st auth.AccountStore) {
	if st == nil {
		return
	}
	p := a.panel
	if _, ok := p.auth.(sessionCookier); !ok {
		panic("resource.MountSettings: the authenticator has no SessionCookieName(); the password form's CSRF token cannot bind to the session")
	}
	if len(p.csrfKey) < minCSRFKeyLen {
		panic(fmt.Sprintf("resource.MountSettings: Config.CSRFKey must be at least %d bytes: the change-password POST is CSRF-protected", minCSRFKeyLen))
	}
	a.store = st
	a.epoch, _ = st.(auth.EpochAccountStore)
}

// mountEntry mounts one page's GET route; a page served at its own URL has none.
func (a *settingsArea) mountEntry(e settingsEntry) {
	if e.URL != "" {
		return
	}
	a.panel.MountPage(PageSpec{Path: settingsPath + "/" + e.ID, RequiredRole: e.RequiredRole, Handler: a.pageHandler(e)})
}

// mountWrites mounts the built-in POST routes once the store can back them.
func (a *settingsArea) mountWrites() {
	if a.epoch == nil || a.writesMounted {
		return
	}
	a.writesMounted = true
	a.panel.MountPage(PageSpec{Path: settingsPath + "/" + settingsPasswordID, Method: http.MethodPost, Handler: a.changePassword})
	a.panel.MountPage(PageSpec{Path: settingsPath + "/" + settingsSessionsID, Method: http.MethodPost, Handler: a.signOutOthers})
}

// validateURLPageRole panics when a URL entry names a role the authenticator
// cannot check: its link would be hidden from everyone, silently.
func (a *settingsArea) validateURLPageRole(pg SettingsPage) {
	if pg.URL == "" || pg.RequiredRole == "" {
		return
	}
	if _, ok := a.panel.auth.(RoleAuthenticator); !ok {
		panic(fmt.Sprintf("resource.MountSettings: page %q has a RequiredRole but the authenticator does not implement RoleAuthenticator", pg.ID))
	}
}

// validatePage panics (setup time, fail-closed) on a page the area cannot serve.
func (a *settingsArea) validatePage(pg SettingsPage) {
	switch {
	case !settingsIDRE.MatchString(pg.ID):
		panic(fmt.Sprintf("resource.MountSettings: page ID %q must match %s", pg.ID, settingsIDRE))
	case a.seen[pg.ID]:
		panic(fmt.Sprintf("resource.MountSettings: page ID %q is used twice or is a built-in page", pg.ID))
	case pg.URL != "" && (pg.Body != nil || pg.BodyFunc != nil):
		panic(fmt.Sprintf("resource.MountSettings: page %q sets URL and a Body; a page served at its own URL has no body here", pg.ID))
	case pg.URL != "" && (!strings.HasPrefix(pg.URL, "/") || strings.HasPrefix(pg.URL, "//")):
		panic(fmt.Sprintf("resource.MountSettings: page %q URL %q must be a path on this host", pg.ID, pg.URL))
	case pg.URL == "" && pg.Body == nil && pg.BodyFunc == nil:
		panic(fmt.Sprintf("resource.MountSettings: page %q has no Body or BodyFunc", pg.ID))
	case pg.Title == "":
		panic(fmt.Sprintf("resource.MountSettings: page %q has no Title", pg.ID))
	}
}

func (a *settingsArea) consumerEntries(pages []SettingsPage) []settingsEntry {
	var out []settingsEntry
	for _, pg := range pages {
		a.validatePage(pg)
		a.validateURLPageRole(pg)
		if pg.Group != SettingsGroupPersonal {
			pg.Group = SettingsGroupWorkspace
		}
		a.seen[pg.ID] = true
		body := func(r *http.Request) templ.Component {
			if pg.BodyFunc != nil {
				return pg.BodyFunc(r)
			}
			return pg.Body
		}
		out = append(out, settingsEntry{
			SettingsPage: pg,
			visible: func(a *settingsArea, r *http.Request, _ *auth.Account) bool {
				return a.roleOK(r.Context(), pg.RequiredRole)
			},
			body: func(_ *settingsArea, r *http.Request, _ *auth.Account, _ settingsFlash) templ.Component {
				return body(r)
			},
		})
	}
	return out
}

func (a *settingsArea) roleOK(ctx context.Context, role string) bool {
	if role == "" {
		return true
	}
	ra, ok := a.panel.auth.(RoleAuthenticator)
	return ok && ra.HasRole(ctx, role)
}

// identity returns the signed-in operator's current row and the issue time (Unix
// ms) of the session that asked, or (nil, 0) when the panel has no per-operator
// identity (HMACAuth) or no Store.
func (a *settingsArea) identity(r *http.Request) (*auth.Account, int64) {
	if a.store == nil {
		return nil, 0
	}
	sess, ok := auth.SessionFrom(r.Context())
	if !ok {
		return nil, 0
	}
	acct, err := a.store.GetByID(r.Context(), sess.UserID)
	if err != nil {
		slog.ErrorContext(r.Context(), "resource: settings could not load the session account", "err", err)
		return nil, 0
	}
	return acct, sess.IssuedAtMs
}

func (a *settingsArea) account(r *http.Request) *auth.Account {
	acct, _ := a.identity(r)
	return acct
}

func (a *settingsArea) visiblePages(r *http.Request, acct *auth.Account) []settingsEntry {
	var out []settingsEntry
	for _, e := range a.pages {
		if e.visible(a, r, acct) {
			out = append(out, e)
		}
	}
	return out
}

func (a *settingsArea) redirectToFirst(w http.ResponseWriter, r *http.Request) {
	pages := a.visiblePages(r, a.account(r))
	if len(pages) == 0 {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, pages[0].hrefIn(a), http.StatusFound)
}

// hrefIn is where the entry's link goes: its own URL, or the area's page.
func (e settingsEntry) hrefIn(a *settingsArea) string {
	if e.URL != "" {
		return e.URL
	}
	return a.url + e.ID + "/"
}

func (a *settingsArea) nav(ctx context.Context, strs Strings, pages []settingsEntry, activeID string) []components.SettingsNavGroup {
	personal := components.SettingsNavGroup{Label: strs.SettingsGroupPersonal}
	work := components.SettingsNavGroup{Label: strs.SettingsGroupWorkspace}
	for _, e := range pages {
		it := components.SettingsNavItem{Title: e.titleFor(strs), URL: e.hrefIn(a), Active: e.ID == activeID}
		if e.Badge != nil {
			it.Badge = e.Badge(ctx)
		}
		if e.Group == SettingsGroupPersonal {
			personal.Items = append(personal.Items, it)
		} else {
			work.Items = append(work.Items, it)
		}
	}
	var out []components.SettingsNavGroup
	for _, g := range []components.SettingsNavGroup{personal, work} {
		if len(g.Items) > 0 {
			out = append(out, g)
		}
	}
	return out
}

func (e settingsEntry) titleFor(s Strings) string {
	if e.title != nil {
		return e.title(s)
	}
	return e.Title
}

func (e settingsEntry) subtitleFor(s Strings) string {
	if e.subtitle != nil {
		return e.subtitle(s)
	}
	return e.Subtitle
}

func (a *settingsArea) pageHandler(e settingsEntry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		flash := settingsFlash{}
		if e.ID == securityPageID {
			q := r.URL.Query()
			if q.Get("changed") == "1" {
				flash.OK = strs(r).PasswordChanged
			}
			if q.Get("sessions") == "1" {
				flash.OK = strs(r).SessionsDone
			}
		}
		a.render(w, r, e.ID, http.StatusOK, flash)
	}
}

// statusOnWrite makes the first body write carry status, after RenderPage has
// set its headers.
type statusOnWrite struct {
	http.ResponseWriter
	status int
	sent   bool
}

func (w *statusOnWrite) Write(b []byte) (int, error) {
	if !w.sent {
		w.sent = true
		w.WriteHeader(w.status)
	}
	return w.ResponseWriter.Write(b)
}

func (a *settingsArea) render(w http.ResponseWriter, r *http.Request, id string, status int, flash settingsFlash) {
	acct := a.account(r)
	var entry *settingsEntry
	for _, e := range a.visiblePages(r, acct) {
		if e.ID == id {
			entry = &e
			break
		}
	}
	if entry == nil {
		http.NotFound(w, r)
		return
	}
	s := strs(r)
	pages := a.visiblePages(r, acct)
	layout := components.SettingsLayout{
		Heading: s.Settings, NavLabel: s.SettingsNavLabel, Nav: a.nav(r.Context(), s, pages, id),
		Title: entry.titleFor(s), Subtitle: entry.subtitleFor(s),
	}
	body := entry.body(a, r, acct, flash)
	content := templ.ComponentFunc(func(ctx context.Context, w2 io.Writer) error {
		return components.SettingsLayoutView(layout).Render(templ.WithChildren(ctx, body), w2)
	})
	sw := &statusOnWrite{ResponseWriter: w, status: status}
	// The sidebar heading is the panel's name, like every built-in page.
	if err := a.panel.RenderPage(sw, r, a.panel.title, "", content); err != nil {
		slog.ErrorContext(r.Context(), "resource: settings render failed", "page", id, "err", err)
	}
}

// ---- built-in pages ---------------------------------------------------------

func builtinSettingsPages() []settingsEntry {
	return []settingsEntry{
		{
			SettingsPage: SettingsPage{ID: "profile", Group: SettingsGroupPersonal},
			title:        func(s Strings) string { return s.SettingsProfile },
			subtitle:     func(s Strings) string { return s.ProfileHint },
			visible:      func(a *settingsArea, r *http.Request, _ *auth.Account) bool { return a.hasSession(r) },
			body:         profileBody,
		},
		{
			SettingsPage: SettingsPage{ID: securityPageID, Group: SettingsGroupPersonal},
			title:        func(s Strings) string { return s.SettingsSecurity },
			visible: func(a *settingsArea, _ *http.Request, acct *auth.Account) bool {
				return acct != nil && (a.epoch != nil || a.panel.totp != nil)
			},
			body: securityBody_,
		},
		{
			SettingsPage: SettingsPage{ID: "appearance", Group: SettingsGroupPersonal},
			title:        func(s Strings) string { return s.SettingsAppearance },
			visible:      func(*settingsArea, *http.Request, *auth.Account) bool { return true },
			body: func(_ *settingsArea, r *http.Request, _ *auth.Account, _ settingsFlash) templ.Component {
				return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
					return components.SettingsSectionView(components.SettingsSection{Rows: shell.ThemeRows(ctx)}).Render(ctx, w)
				})
			},
		},
	}
}

func (a *settingsArea) hasSession(r *http.Request) bool {
	_, ok := auth.SessionFrom(r.Context())
	return ok
}

func profileBody(a *settingsArea, r *http.Request, acct *auth.Account, _ settingsFlash) templ.Component {
	s := strs(r)
	prof := a.panel.profileFor(r)
	name, email, role := prof.Name, "", prof.Role
	if acct != nil {
		name, email, role = acct.Name, acct.Email, acct.Role
		if name == "" {
			name = prof.Name
		}
	}
	rows := []components.SettingsRow{{Label: s.SignedInAs(name)}, {Label: s.ProfileName, Control: statusWord(name)}}
	if email != "" {
		rows = append(rows, components.SettingsRow{Label: s.ProfileEmail, Control: statusWord(email)})
	}
	if role != "" {
		rows = append(rows, components.SettingsRow{Label: s.ProfileRole, Control: statusWord(role)})
	}
	rows = append(rows, components.SettingsRow{Label: s.Logout, Control: logoutButton(a.panel.basePath+"/logout", s.Logout)})
	return components.SettingsSectionView(components.SettingsSection{Rows: rows})
}

func securityBody_(a *settingsArea, r *http.Request, acct *auth.Account, f settingsFlash) templ.Component {
	s := strs(r)
	var sections []components.SettingsSection
	if a.epoch != nil {
		sections = append(sections, components.SettingsSection{
			Title:    s.PasswordRow,
			Subtitle: s.PasswordHint,
			Body:     passwordForm(passwordFormData{Action: a.url + settingsPasswordID + "/", Token: a.panel.CSRFToken(r)}),
		})
	}
	if a.epoch != nil {
		sections = append(sections, components.SettingsSection{
			Title:    s.SessionsRow,
			Subtitle: s.SessionsHint,
			Body:     sessionsForm(passwordFormData{Action: a.url + settingsSessionsID + "/", Token: a.panel.CSRFToken(r)}),
		})
	}
	if t := a.panel.totp; t != nil {
		row := components.SettingsRow{Label: s.TwoFactorOff, Control: linkButton(t.url("enroll"), s.TwoFactorEnable)}
		if acct.TOTPEnabled {
			row = components.SettingsRow{Label: s.TwoFactorOn, Control: linkPair(t.url("regenerate"), s.RecoveryRegenerateBtn, t.url("disable"), s.TOTPDisable)}
		}
		sections = append(sections, components.SettingsSection{Title: s.TwoFactorRow, Subtitle: s.TwoFactorHint, Rows: []components.SettingsRow{row}})
	}
	return securityBody(f, sections)
}

// epochRequest is the shared front half of the two epoch POSTs: it admits only
// a signed-in account on an EpochStore, caps and parses the body, verifies CSRF,
// and applies the per-account throttle. A rejected request has been answered.
func (a *settingsArea) epochRequest(w http.ResponseWriter, r *http.Request) (acct *auth.Account, iat int64, current string, release func(), ok bool) {
	shell.SecurityHeaders(w)
	acct, iat = a.identity(r)
	if acct == nil || a.epoch == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, 0, "", nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSettingsForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return nil, 0, "", nil, false
	}
	if !a.panel.verifyCSRFToken(w, r, "resource: settings CSRF verification failed") {
		return nil, 0, "", nil, false
	}
	// With a limiter that is checked without counting, gate, verify and record
	// must be one step per account: otherwise every request that reaches the
	// gate before the first failures are recorded (bcrypt takes ~200 ms) passes.
	release = func() {}
	if _, ok := a.limiter.(auth.BlockedChecker); ok {
		release = a.attempts.lock(acct.ID)
	}
	if !a.throttleGate(w, r, acct.ID) {
		release()
		return nil, 0, "", nil, false
	}
	return acct, iat, r.PostForm.Get("current_password"), release, true
}

// keyedMutex is a per-key lock whose entries exist only while held or awaited,
// so the map cannot grow with the number of accounts seen.
type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*keyedEntry
}

type keyedEntry struct {
	mu   sync.Mutex
	refs int
}

// lock blocks until key is free and returns its unlock.
func (k *keyedMutex) lock(key string) func() {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*keyedEntry{}
	}
	e := k.m[key]
	if e == nil {
		e = &keyedEntry{}
		k.m[key] = e
	}
	e.refs++
	k.mu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		k.mu.Lock()
		if e.refs--; e.refs == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
}

// epochFailed answers an auth.ChangePassword / RevokeOtherSessions error. It
// returns true when err was non-nil and the response has been written, false
// when the operation went through.
func (a *settingsArea) epochFailed(w http.ResponseWriter, r *http.Request, acct *auth.Account, err error) bool {
	s := strs(r)
	page := func(status int, msg string) { a.render(w, r, securityPageID, status, settingsFlash{Err: msg}) }
	switch {
	case err == nil:
		return false
	case errors.Is(err, auth.ErrReauthFailed):
		a.recordFailure(r, acct.ID)
		page(http.StatusForbidden, s.ErrPasswordCurrent)
	case errors.Is(err, auth.ErrSessionStale):
		// This session was revoked after Require admitted it (a password change
		// or sign-out elsewhere won). Nothing was written and nothing is minted.
		http.Redirect(w, r, a.panel.basePath+"/login", http.StatusSeeOther)
	case errors.Is(err, auth.ErrPasswordTooShort):
		page(http.StatusBadRequest, s.ErrPasswordShort(auth.MinPasswordLength))
	case errors.Is(err, auth.ErrPasswordTooLong):
		page(http.StatusBadRequest, s.ErrPasswordLong(auth.MaxPasswordBytes))
	case errors.Is(err, auth.ErrPasswordUnchanged):
		page(http.StatusBadRequest, s.ErrPasswordUnchanged)
	default:
		// Wraps store/hash failures only; the auth functions never put a
		// password or hash into an error.
		slog.ErrorContext(r.Context(), "resource: settings epoch operation failed", "account", acct.ID, "err", err)
		page(http.StatusInternalServerError, s.ErrPasswordUnavailable)
	}
	return true
}

// finishEpoch replaces the caller's session from the epoch the store stamped and
// redirects to okURL. When no replacement can be minted the change still
// happened, so it must not look like a success: the operator is told to sign in
// again.
func (a *settingsArea) finishEpoch(w http.ResponseWriter, r *http.Request, acct *auth.Account, epoch time.Time, okURL, signInMsg string) {
	rf, ok := a.panel.auth.(sessionRefresher)
	var err error
	if ok {
		err = rf.RefreshSession(w, r, epoch)
	}
	if !ok || err != nil {
		if err != nil {
			slog.ErrorContext(r.Context(), "resource: re-issuing the session after an epoch change failed", "account", acct.ID, "err", err)
		}
		a.renderSignInAgain(w, r, signInMsg)
		return
	}
	http.Redirect(w, r, okURL, http.StatusSeeOther)
}

func (a *settingsArea) renderSignInAgain(w http.ResponseWriter, r *http.Request, msg string) {
	sw := &statusOnWrite{ResponseWriter: w, status: http.StatusOK}
	content := signInAgain(msg, a.panel.basePath+"/login", strs(r).SignIn)
	if err := a.panel.RenderPage(sw, r, a.panel.title, "", content); err != nil {
		slog.ErrorContext(r.Context(), "resource: sign-in-again page failed", "err", err)
	}
}

// signOutOthers ends every session but the caller's, after the operator
// re-proves the current password: the epoch is stamped conditionally on this
// session still being current, and the caller's session is re-issued from the
// stamp the store returned.
func (a *settingsArea) signOutOthers(w http.ResponseWriter, r *http.Request) {
	acct, iat, current, release, ok := a.epochRequest(w, r)
	if !ok {
		return
	}
	defer release()
	epoch, err := auth.RevokeOtherSessions(r.Context(), a.epoch, acct, iat, current)
	if a.epochFailed(w, r, acct, err) {
		return
	}
	a.finishEpoch(w, r, acct, epoch, a.url+"security/?sessions=1", strs(r).SessionsDoneSignIn)
}

// changePassword is POST settings/security/password/.
func (a *settingsArea) changePassword(w http.ResponseWriter, r *http.Request) {
	acct, iat, current, release, ok := a.epochRequest(w, r)
	if !ok {
		return
	}
	defer release()
	next, repeat := r.PostForm.Get("new_password"), r.PostForm.Get("repeat_password")
	if next != repeat {
		a.render(w, r, securityPageID, http.StatusBadRequest, settingsFlash{Err: strs(r).ErrPasswordMismatch})
		return
	}
	epoch, err := auth.ChangePassword(r.Context(), a.epoch, acct, iat, current, next)
	if a.epochFailed(w, r, acct, err) {
		return
	}
	a.finishEpoch(w, r, acct, epoch, a.url+"security/?changed=1", strs(r).PasswordChangedSignIn)
}

// throttleGate is the per-account throttle, fail-closed. With a limiter that can
// answer "blocked?" without counting (auth.BlockedChecker, which the default
// in-process limiter is) only FAILED current-password checks count (see
// recordFailure): successes and CSRF failures do not. With one that cannot, every
// attempt that reaches this point counts, the conservative fallback.
func (a *settingsArea) throttleGate(w http.ResponseWriter, r *http.Request, accountID string) bool {
	key := "pwchange:" + accountID
	var blocked bool
	var err error
	if bc, ok := a.limiter.(auth.BlockedChecker); ok {
		blocked, err = bc.Blocked(r.Context(), key, a.rate.Limit, a.rate.Window)
	} else {
		var allowed bool
		allowed, err = a.limiter.Allow(r.Context(), key, a.rate.Limit, a.rate.Window)
		blocked = !allowed
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "resource: password-change rate limiter error; denying", "err", err)
	}
	if err == nil && !blocked {
		return true
	}
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(a.rate.Window.Seconds()))))
	a.render(w, r, securityPageID, http.StatusTooManyRequests, settingsFlash{Err: strs(r).ErrPasswordThrottled})
	return false
}

// recordFailure counts one failed current-password check, for limiters that
// throttleGate checks without counting.
func (a *settingsArea) recordFailure(r *http.Request, accountID string) {
	if _, ok := a.limiter.(auth.BlockedChecker); !ok {
		return // already counted by throttleGate
	}
	if _, err := a.limiter.Allow(r.Context(), "pwchange:"+accountID, a.rate.Limit, a.rate.Window); err != nil {
		slog.ErrorContext(r.Context(), "resource: recording a failed password check failed", "err", err)
	}
}

// MountSettingsAction mounts a POST route under a consumer settings page,
// {BasePath}/settings/{pageID}/{spec.Path}, for that page's forms and switches.
// It applies the PAGE'S RequiredRole (a spec that names a different one panics),
// the guard and CSRF verification with form parsing, exactly like MountAction,
// so a page's writes cannot be weaker than its reads. Call it after
// MountSettings and before Handler(); panics on an unknown or built-in page.
func (p *Panel) MountSettingsAction(pageID string, spec ActionSpec) {
	if p.settings == nil {
		panic("resource: MountSettingsAction called before MountSettings")
	}
	var entry *settingsEntry
	for i := range p.settings.pages {
		if p.settings.pages[i].ID == pageID {
			entry = &p.settings.pages[i]
		}
	}
	if entry == nil || entry.title != nil {
		panic(fmt.Sprintf("resource: MountSettingsAction: %q is not a consumer settings page", pageID))
	}
	if spec.RequiredRole != "" && spec.RequiredRole != entry.RequiredRole {
		panic(fmt.Sprintf("resource: MountSettingsAction: the action's RequiredRole %q differs from page %q's %q; actions inherit the page's role", spec.RequiredRole, pageID, entry.RequiredRole))
	}
	spec.RequiredRole = entry.RequiredRole
	spec.Path = settingsPath + "/" + pageID + "/" + strings.Trim(spec.Path, "/")
	p.MountAction(spec)
}

func itoa(n int) string { return strings.TrimSpace(strconv.Itoa(n)) }

// accountStoreProvider is implemented by *auth.BcryptTOTPAuth: the authenticator
// that owns the per-operator accounts the built-in settings pages are about.
type accountStoreProvider interface {
	AccountStore() auth.AccountStore
}

// mountDefaultSettings mounts the settings area when the consumer did not: it
// runs from finalize (Handler()), so an explicit MountSettings, which must
// precede Handler, always came first and is never doubled.
//
// With an authenticator that exposes its account store the area gets it, so the
// profile e-mail, change-password and sign-out-elsewhere rows work; without one
// (HMACAuth) the area is Appearance only. It does not panic: a default that
// crashes a consumer's startup is worse than a missing page. A path already
// taken by a Resource or MountPage named "settings" costs the area (logged); a
// missing CSRFKey or session cookie name costs only the account rows (logged).
func (p *Panel) mountDefaultSettings() {
	if p.settings != nil || p.settingsOff || p.auth == nil {
		return
	}
	for _, raw := range p.pagePaths {
		if takesSettingsPath(raw) {
			slog.Warn("resource: default settings area skipped, the path is taken by MountPage", "path", raw)
			return
		}
	}
	for _, r := range p.resources {
		if takesSettingsPath(r.Name) {
			slog.Warn("resource: default settings area skipped, a Resource owns the settings path", "resource", r.Name)
			return
		}
	}
	cfg := SettingsConfig{}
	if prov, ok := p.auth.(accountStoreProvider); ok {
		cfg.Store = prov.AccountStore()
		if _, ok := p.auth.(sessionCookier); !ok || len(p.csrfKey) < minCSRFKeyLen {
			slog.Warn("resource: default settings area mounted without the account rows: the password form needs Config.CSRFKey of at least 32 bytes and a session cookie name")
			cfg.Store = nil
		}
	}
	p.mountSettings(cfg)
}

// settingsActiveKey marks a request whose page is drawn inside the settings
// frame, so the sidebar gear renders as the current page.
type settingsActiveKey struct{}

// RenderSettings renders body inside the settings frame (heading, sub-navigation
// with activeID highlighted, title and subtitle above the body) and the panel
// chrome, with the given HTTP status. It is how a page the consumer serves
// itself (a SettingsPage with URL, a POST result, a form that re-renders with
// errors) sits in the area: the handler keeps its route, its gate and its status
// codes. title "" omits the page heading, for a body that draws its own (a
// Resource list). The sub-navigation lists the pages the request's role may
// open; the frame is never the gate, wrap the route in Panel.MountPage with a
// RequiredRole or check it yourself.
//
// It returns an error when the settings area is not mounted (opted out) or the
// render fails; nothing has been written in the first case.
func (p *Panel) RenderSettings(w http.ResponseWriter, r *http.Request, activeID string, status int, title, subtitle string, body templ.Component) error {
	a := p.settings
	if a == nil {
		return errors.New("resource: RenderSettings: the settings area is not mounted")
	}
	// Install the panel's strings first: a handler on the consumer's own mux never
	// passed through Handler(), and the frame must speak the chrome's language.
	ctx := i18n.WithMerged(context.WithValue(r.Context(), settingsActiveKey{}, true), p.strings)
	r = r.WithContext(ctx)
	s := strs(r)
	pages := a.visiblePages(r, a.account(r))
	layout := components.SettingsLayout{
		Heading: s.Settings, NavLabel: s.SettingsNavLabel, Nav: a.nav(r.Context(), s, pages, activeID),
		Title: title, Subtitle: subtitle,
	}
	content := templ.ComponentFunc(func(ctx context.Context, w2 io.Writer) error {
		return components.SettingsLayoutView(layout).Render(templ.WithChildren(ctx, body), w2)
	})
	sw := &statusOnWrite{ResponseWriter: w, status: status}
	return p.RenderPage(sw, r, p.title, "", content)
}

// inSettingsFrame wraps a Resource page in the settings frame when the Resource
// asked for it (Resource.SettingsPage), and marks the request so the gear is
// active. The page keeps its own heading, so the frame adds none.
func (p *Panel) inSettingsFrame(req *http.Request, r Resource, content templ.Component) (templ.Component, *http.Request) {
	if r.SettingsPage == "" || p.settings == nil {
		return content, req
	}
	a := p.settings
	req = req.WithContext(context.WithValue(req.Context(), settingsActiveKey{}, true))
	s := strs(req)
	layout := components.SettingsLayout{
		Heading: s.Settings, NavLabel: s.SettingsNavLabel,
		Nav: a.nav(req.Context(), s, a.visiblePages(req, a.account(req)), r.SettingsPage),
	}
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		return components.SettingsLayoutView(layout).Render(templ.WithChildren(ctx, content), w)
	}), req
}

// settingsActive reports whether req is a page of the settings area: a built-in
// or consumer page under {base}/settings/, a page served at a SettingsPage.URL
// (itself or below it), or one rendered through RenderSettings.
func (p *Panel) settingsActive(req *http.Request) bool {
	a := p.settings
	if a == nil {
		return false
	}
	if v, _ := req.Context().Value(settingsActiveKey{}).(bool); v {
		return true
	}
	path := req.URL.Path
	if strings.HasPrefix(path, a.url) || path == strings.TrimSuffix(a.url, "/") {
		return true
	}
	for _, e := range a.pages {
		if u := strings.TrimSuffix(e.URL, "/"); u != "" && (path == u || strings.HasPrefix(path, u+"/")) {
			return true
		}
	}
	return false
}

// validateSettingsPages fails closed on a Resource that points at a settings
// entry that does not exist: its pages would otherwise render with no frame and
// no sidebar item, unreachable. Runs from finalize, once every Register and
// MountSettings has happened (they may come in either order).
func (p *Panel) validateSettingsPages() {
	for _, r := range p.resources {
		if r.SettingsPage == "" {
			continue
		}
		if p.settings == nil {
			panic(fmt.Sprintf("resource %q: SettingsPage %q needs the settings area, which is not mounted (MountSettings(Disabled) or a path collision)", r.Name, r.SettingsPage))
		}
		var entry *settingsEntry
		for i := range p.settings.pages {
			if p.settings.pages[i].ID == r.SettingsPage {
				entry = &p.settings.pages[i]
			}
		}
		switch {
		case entry == nil:
			panic(fmt.Sprintf("resource %q: SettingsPage %q is not a registered settings page", r.Name, r.SettingsPage))
		case entry.URL != p.basePath+"/"+r.Name:
			panic(fmt.Sprintf("resource %q: SettingsPage %q must be a URL entry whose URL is exactly the Resource's list path %s/%s, no trailing slash (got %q)", r.Name, r.SettingsPage, p.basePath, r.Name, entry.URL))
		case entry.RequiredRole != r.RequiredRole:
			panic(fmt.Sprintf("resource %q: SettingsPage %q has RequiredRole %q but the Resource has %q: the link and the route would decide differently", r.Name, r.SettingsPage, entry.RequiredRole, r.RequiredRole))
		}
	}
}

// takesSettingsPath reports whether a registered path (or Resource name) is the
// settings route or below it. The mux matches DECODED segments, so the first
// segment is decoded on its own: "%73ettings" is "settings", while
// "settings%2Fx" is one literal segment and is not.
func takesSettingsPath(raw string) bool {
	first, _, _ := strings.Cut(strings.Trim(raw, "/"), "/")
	seg, err := url.PathUnescape(first)
	if err != nil {
		seg = first
	}
	return seg == settingsPath
}
