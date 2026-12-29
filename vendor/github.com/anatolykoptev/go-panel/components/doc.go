// Package components is go-panel's library of pure-presentation templ blocks:
// the pieces an admin page is assembled from, so no consumer hand-writes them.
//
// Import constraint: this package imports ONLY github.com/a-h/templ and
// standard-library packages. No net/http, no internal go-panel packages.
// The constraint is enforced by components/boundary_test.go (F2).
//
// Start with Grid: render a page with
//
//	p.RenderPage(w, r, "Dashboard", "dashboard", components.Grid(
//	    components.StatCardView(components.StatCard{Label: "Open", Value: "12", Href: "/admin/leads?status=open"}),
//	))
//
// What is here (DESIGN.md, "Components → Index", says when to use each):
//
//   - Metrics: Grid + StatCardView (StatCard), KPIStrip (KPI), Sparkline. A card
//     or KPI cell with a same-origin Href is one link to the list behind it.
//   - Charts: RingView (Ring, a share of a total as a donut), BarListView
//     (BarList, rows scaled to a GIVEN total — never the largest row),
//     ColumnsView (Columns, counts over time scaled to the series max).
//   - Messages: NoticeView (Notice, levels NoticeInfo/Warn/Danger/Muted); renders
//     nothing when Text is empty.
//   - Work queues: QueueList and QueueRowView (QueueRow, RowAction), StepperView
//     (Stepper, Step), FunnelView (Funnel), Timeline (TimelineItem).
//   - Grouped lists: Group (the one container) with ListRows / ListRowView
//     (ListRow: title, second line, trailing value or action).
//   - Time and places: OccupancyBoard (Occupancy), UnitStrip and UnitLegend
//     (UnitRow, Unit).
//   - Settings: SettingsLayoutView, SettingsSectionView, SettingsRowView, SwitchView
//     (Switch), ThemeSkinControlView and ThemeModeControlView (ThemeChoice, built
//     by shell.ThemeRows).
//   - Shared vocabulary: Tone (a closed colour set, never a class string), Variant
//     (button look), Trend, PostAction (a state-changing button: a real POST form
//     with hx-post on top, CSRF token from resource.Panel.CSRFToken).
//
// Every string field is escaped by templ; every Href is sanitised. Colour is
// always accompanied by text.
package components
