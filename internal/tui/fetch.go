package tui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/prdlk/gh-stars/internal/store"
)

const (
	infoWidth    = 36 // outer width of the information pane
	stackBelow   = 90 // narrower windows stack the panes
	stackedLines = 8  // information lines kept when stacked
	labelWidth   = 10
)

type fetchKeys struct {
	Scroll, Page, Ends, Top, Bottom, Browser, Refresh, Back, Quit key.Binding
}

func newFetchKeys(standalone bool) fetchKeys {
	back := "back"
	if standalone {
		back = "quit"
	}
	return fetchKeys{
		Scroll:  key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "scroll")),
		Page:    key.NewBinding(key.WithKeys("pgup", "pgdown"), key.WithHelp("pgup/pgdn", "page")),
		Ends:    key.NewBinding(key.WithKeys("g", "G"), key.WithHelp("g/G", "top/end")),
		Top:     key.NewBinding(key.WithKeys("g", "home")),
		Bottom:  key.NewBinding(key.WithKeys("G", "end")),
		Browser: key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "browser")),
		Refresh: key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
		Back:    key.NewBinding(key.WithKeys("q", "esc"), key.WithHelp("q", back)),
		Quit:    key.NewBinding(key.WithKeys("ctrl+c")),
	}
}

func (k fetchKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.Scroll, k.Page, k.Ends, k.Browser, k.Refresh, k.Back}
}

func (k fetchKeys) FullHelp() [][]key.Binding { return [][]key.Binding{k.ShortHelp()} }

// renderedMsg carries one Glamour rendering of a README.
type renderedMsg struct {
	gen   uint64
	width int
	out   string
	err   error
}

// refreshedMsg carries the result of the Refresh callback.
type refreshedMsg struct {
	d   *Detail
	err error
}

type fetchModel struct {
	ctx        context.Context
	detail     *Detail
	refresh    func(ctx context.Context, d *Detail) (*Detail, error)
	open       func(url string) error
	standalone bool
	dark       bool

	width, height int
	vp            viewport.Model
	readme        string         // sanitized raw README
	gen           uint64         // identifies readme and style
	cache         map[int]string // rendered README by viewport width, for gen
	pending       map[int]bool   // widths being rendered for gen
	shown         bool           // vp has content

	status     string
	refreshing bool
	keys       fetchKeys
	help       help.Model
}

func newFetchModel(ctx context.Context, d *Detail, refresh func(context.Context, *Detail) (*Detail, error),
	open func(string) error, standalone, dark bool,
) *fetchModel {
	m := &fetchModel{ctx: ctx, refresh: refresh, open: open, standalone: standalone, dark: dark,
		keys: newFetchKeys(standalone), help: help.New()}
	m.help.ShortSeparator = " · "
	m.help.Styles = help.DefaultStyles(dark)
	m.keys.Refresh.SetEnabled(refresh != nil)
	m.keys.Browser.SetEnabled(open != nil)
	m.vp = viewport.New()
	m.vp.SoftWrap = true
	m.setDetail(d)
	return m
}

func (m *fetchModel) setDetail(d *Detail) {
	m.detail = d
	m.readme = strings.TrimSpace(sanitize(d.Readme))
	m.resetRender()
	m.shown = false
	m.vp.SetYOffset(0)
}

// resetRender drops every rendering, after a content or style change.
func (m *fetchModel) resetRender() {
	m.gen = genSeq.Add(1)
	m.cache = map[int]string{}
	m.pending = map[int]bool{}
}

func (m *fetchModel) style() string {
	if m.dark {
		return "dark"
	}
	return "light"
}

// update handles msg; back reports that the user left an embedded view.
func (m *fetchModel) update(msg tea.Msg) (cmd tea.Cmd, back bool) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		return m.resize(msg.Width, msg.Height), false
	case tea.BackgroundColorMsg:
		if msg.IsDark() == m.dark {
			return nil, false
		}
		m.dark = msg.IsDark()
		m.help.Styles = help.DefaultStyles(m.dark)
		m.resetRender()
		return m.ensureRender(), false
	case renderedMsg:
		if msg.gen != m.gen {
			return nil, false
		}
		delete(m.pending, msg.width)
		if msg.err != nil {
			m.status = "render: " + msg.err.Error()
			return nil, false
		}
		m.cache[msg.width] = msg.out
		if msg.width == m.vp.Width() {
			m.setContent(msg.out)
		}
	case refreshedMsg:
		m.refreshing = false
		if msg.err != nil {
			m.status = "refresh: " + msg.err.Error()
			return nil, false
		}
		m.status = ""
		m.setDetail(msg.d)
		return m.resize(m.width, m.height), false
	case openedMsg:
		if msg.err != nil {
			m.status = "browser: " + msg.err.Error()
		}
	case tea.MouseWheelMsg:
		m.vp, cmd = m.vp.Update(msg)
		return cmd, false
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, m.keys.Quit):
			return tea.Quit, false
		case key.Matches(msg, m.keys.Back):
			if m.standalone {
				return tea.Quit, false
			}
			return nil, true
		case key.Matches(msg, m.keys.Top):
			m.vp.GotoTop()
		case key.Matches(msg, m.keys.Bottom):
			m.vp.GotoBottom()
		case key.Matches(msg, m.keys.Browser):
			return openCmd(m.open, m.detail.Repo.URL), false
		case key.Matches(msg, m.keys.Refresh):
			return m.startRefresh(), false
		default:
			m.vp, cmd = m.vp.Update(msg)
			return cmd, false
		}
	}
	return nil, false
}

func (m *fetchModel) startRefresh() tea.Cmd {
	if m.refreshing || m.refresh == nil {
		return nil
	}
	m.refreshing = true
	m.status = "refreshing…"
	ctx, refresh, d := m.ctx, m.refresh, m.detail
	return func() tea.Msg {
		nd, err := refresh(ctx, d)
		if err == nil && nd == nil {
			err = errors.New("no data")
		}
		return refreshedMsg{nd, err}
	}
}

// resize lays out the panes for a w×h window and asks for a rendering at the
// new README width when none is cached.
func (m *fetchModel) resize(w, h int) tea.Cmd {
	m.width, m.height = w, h
	m.help.SetWidth(max(w-1, 0))
	ow, oh := m.readmeBox()
	m.vp.SetWidth(max(ow-4, 0))
	m.vp.SetHeight(max(oh-2, 0))
	return m.ensureRender()
}

func (m *fetchModel) ensureRender() tea.Cmd {
	if m.readme == "" {
		m.setContent(styleDim.Render("No README."))
		return nil
	}
	w := m.vp.Width()
	if out, ok := m.cache[w]; ok {
		m.setContent(out)
		return nil
	}
	if !m.shown {
		m.setContent(m.readme)
	}
	if w <= 0 || m.pending[w] {
		return nil
	}
	m.pending[w] = true
	return renderCmd(m.gen, m.readme, m.style(), w)
}

func (m *fetchModel) setContent(s string) {
	m.vp.SetContent(s)
	m.shown = true
}

func renderCmd(gen uint64, text, style string, width int) tea.Cmd {
	return func() tea.Msg {
		r, err := glamour.NewTermRenderer(glamour.WithStandardStyle(style), glamour.WithWordWrap(width))
		if err != nil {
			return renderedMsg{gen: gen, width: width, err: err}
		}
		out, err := r.Render(text)
		return renderedMsg{gen: gen, width: width, out: strings.TrimRight(out, "\n"), err: err}
	}
}

func (m *fetchModel) stacked() bool { return m.width < stackBelow }

// infoBox returns the outer size of the information pane.
func (m *fetchModel) infoBox() (w, h int) {
	if m.stacked() {
		return m.width, min(len(m.infoLines(m.width-4)), stackedLines) + 2
	}
	return infoWidth, m.height - 2
}

// readmeBox returns the outer size of the README pane.
func (m *fetchModel) readmeBox() (w, h int) {
	if m.stacked() {
		_, ih := m.infoBox()
		return m.width, m.height - 2 - ih
	}
	return m.width - infoWidth, m.height - 2
}

func (m *fetchModel) render() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	r := &m.detail.Repo
	right := m.keys.Back.Help().Key + " " + m.keys.Back.Help().Desc + " "
	if m.status != "" {
		right = m.status + " · " + right
	}
	title := spread(" "+styleBold.Render(oneLine(r.NameWithOwner)), right, m.width)

	iw, ih := m.infoBox()
	info := box("Repository", "", m.infoLines(iw-4), iw, ih)

	rw, rh := m.readmeBox()
	name := m.detail.ReadmePath
	if name == "" {
		name = "README"
	}
	pct := ""
	if m.readme != "" {
		pct = fmt.Sprintf("%d%%", int(math.Round(m.vp.ScrollPercent()*100)))
	}
	readme := box(oneLine(name), pct, strings.Split(m.vp.View(), "\n"), rw, rh)

	var panes string
	if m.stacked() {
		panes = lipgloss.JoinVertical(lipgloss.Left, info, readme)
	} else {
		panes = lipgloss.JoinHorizontal(lipgloss.Top, info, readme)
	}
	return strings.Join([]string{title, panes, " " + m.help.View(m.keys)}, "\n")
}

// infoLines builds the information pane, each line at most w cells.
func (m *fetchModel) infoLines(w int) []string {
	if w <= 0 {
		return nil
	}
	r := &m.detail.Repo
	var lines []string
	add := func(s string) { lines = append(lines, ansi.Truncate(s, w, "…")) }
	field := func(label, value string) {
		if value != "" {
			add(fmt.Sprintf("%-*s%s", labelWidth, label, value))
		}
	}

	add(fmt.Sprintf("★ %-*s forks %s", labelWidth-1, grouped(r.StargazerCount), grouped(r.ForkCount)))
	add(r.URL)
	if desc := oneLine(deref(r.Description)); desc != "" {
		wrapped := strings.Split(ansi.Wrap(desc, w, ""), "\n")
		if len(wrapped) > 3 {
			wrapped[2] = ansi.Truncate(wrapped[2]+" "+wrapped[3], w, "…")
			wrapped = wrapped[:3]
		}
		lines = append(lines, wrapped...)
	}
	if r.HomepageURL != nil {
		site := strings.TrimSuffix(oneLine(*r.HomepageURL), "/")
		site = strings.TrimPrefix(strings.TrimPrefix(site, "https://"), "http://")
		field("Website", site)
	}
	license := deref(r.LicenseSPDX)
	if license == "" {
		license = "none"
	}
	field("License", oneLine(license))
	field("Languages", languages(r.Languages()))
	field("Topics", strings.Join(r.Topics(), ", "))
	commit := day(r.LastCommitAt)
	if commit == "" {
		commit = day(r.PushedAt)
	}
	switch {
	case commit == "":
		field("Commit", r.Activity)
	case r.Activity == "":
		field("Commit", commit)
	default:
		field("Commit", commit+" ("+r.Activity+")")
	}
	if r.ReleaseTag != nil {
		rel := oneLine(*r.ReleaseTag)
		if d := day(r.ReleaseAt); d != "" {
			rel += " · " + d
		}
		field("Release", rel)
	}
	field("Category", labels(r.Categories, r.PrimaryCategory))
	field("Domains", labels(r.Domains, r.PrimaryDomain))
	if m.detail.Starred {
		field("Starred", dayOf(r.StarredAt))
	} else {
		field("Starred", "no")
	}
	return lines
}

// labels joins the loaded labels, falling back to the primary column.
func labels(all []string, primary *string) string {
	if len(all) == 0 && primary != nil {
		all = []string{*primary}
	}
	if len(all) == 0 {
		return "unclassified"
	}
	return strings.Join(all, ", ")
}

// languages formats languages by share of bytes: "Rust 91% · C 4%".
func languages(langs []store.Lang) string {
	var total int64
	for _, l := range langs {
		total += l.Bytes
	}
	if total <= 0 {
		return ""
	}
	parts := make([]string, 0, len(langs))
	for _, l := range langs {
		pct := int(math.Round(float64(l.Bytes) * 100 / float64(total)))
		p := fmt.Sprintf("%d%%", pct)
		if pct == 0 {
			p = "<1%"
		}
		parts = append(parts, oneLine(l.Name)+" "+p)
	}
	return strings.Join(parts, " · ")
}

// box draws a single-line frame of w×h cells with a title in the top edge,
// optional text at the right of the top edge, and body lines padded by one
// space on each side.
func box(title, right string, body []string, w, h int) string {
	if w < 4 || h < 2 {
		return ""
	}
	inner := w - 4
	tail := styleBorder.Render("┐")
	tailW := 1
	if right != "" {
		tail = " " + right + " " + tail
		tailW += ansi.StringWidth(right) + 2
	}
	head := "┌ " + title + " "
	room := w - tailW - 1
	if ansi.StringWidth(head) > room {
		head = ansi.Truncate(head, room, "…")
	}
	fill := max(w-tailW-ansi.StringWidth(head), 0)
	var b strings.Builder
	b.WriteString(styleBorder.Render("┌") + styleBold.Render(strings.TrimPrefix(head, "┌")))
	b.WriteString(styleBorder.Render(strings.Repeat("─", fill)))
	b.WriteString(tail)
	side := styleBorder.Render("│")
	for i := range h - 2 {
		line := ""
		if i < len(body) {
			line = body[i]
		}
		b.WriteString("\n" + side + " " + fit(line, inner) + " " + side)
	}
	b.WriteString("\n" + styleBorder.Render("└"+strings.Repeat("─", w-2)+"┘"))
	return b.String()
}

// fetchRoot runs a fetchModel on its own, for RunFetch.
type fetchRoot struct{ m *fetchModel }

func (f *fetchRoot) Init() tea.Cmd { return tea.RequestBackgroundColor }

func (f *fetchRoot) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd, _ := f.m.update(msg)
	return f, cmd
}

func (f *fetchRoot) View() tea.View { return newView(f.m.render()) }
