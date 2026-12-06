package tui

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/prdlk/gh-stars/internal/store"
)

// sortCycle is the order the `s` key steps through. "pushed" is accepted from
// the command line but is not part of the cycle.
var sortCycle = []string{"starred", "stars", "commit", "name"}

const (
	colGap  = 2  // spaces between columns
	minDesc = 10 // narrowest DESCRIPTION before another column is dropped
	minRepo = 12
	maxRepo = 28
)

type listKeys struct {
	Move, Up, Down, PageUp, PageDown, Top, Bottom key.Binding
	Filter, Sort, Reverse, Open, Browser, Help    key.Binding
	Clear, Quit                                   key.Binding
}

func newListKeys() listKeys {
	return listKeys{
		Move:     key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "move")),
		Up:       key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
		Down:     key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
		PageUp:   key.NewBinding(key.WithKeys("pgup", "b"), key.WithHelp("pgup", "page up")),
		PageDown: key.NewBinding(key.WithKeys("pgdown", "f"), key.WithHelp("pgdn", "page down")),
		Top:      key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "first")),
		Bottom:   key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "last")),
		Filter:   key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter")),
		Sort:     key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "sort")),
		Reverse:  key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "reverse")),
		Open:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open")),
		Browser:  key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "browser")),
		Help:     key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help")),
		Clear:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "clear filter")),
		Quit:     key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q", "quit")),
	}
}

func (k listKeys) ShortHelp() []key.Binding {
	return []key.Binding{k.Move, k.Filter, k.Sort, k.Reverse, k.Open, k.Browser, k.Help, k.Quit}
}

func (k listKeys) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Up, k.Down, k.PageUp, k.PageDown},
		{k.Top, k.Bottom, k.Filter, k.Clear},
		{k.Sort, k.Reverse, k.Open, k.Browser},
		{k.Help, k.Quit},
	}
}

var (
	keyCtrlC = key.NewBinding(key.WithKeys("ctrl+c"))
	keyEnter = key.NewBinding(key.WithKeys("enter"))
	keyEsc   = key.NewBinding(key.WithKeys("esc"))
	keyArrow = key.NewBinding(key.WithKeys("up", "down"))
)

// row is a loaded repository with its precomputed sort and filter keys.
type row struct {
	repo store.Repo
	name string // lower-case name_with_owner
	hay  string // lower-case filter text
}

func newRow(r store.Repo) *row {
	parts := []string{r.NameWithOwner, deref(r.Description), r.TopicsText, deref(r.PrimaryLanguage),
		deref(r.PrimaryCategory), deref(r.PrimaryDomain)}
	parts = append(parts, r.Categories...)
	parts = append(parts, r.Domains...)
	return &row{repo: r, name: strings.ToLower(r.NameWithOwner), hay: strings.ToLower(strings.Join(parts, "\n"))}
}

// loadedMsg carries the result of ListOptions.Load.
type loadedMsg struct {
	d   *Detail
	err error
}

type listModel struct {
	ctx  context.Context
	opts ListOptions

	all     []*row // sorted
	visible []int  // indexes into all that pass the filter, in sort order
	sortKey string
	asc     bool

	cursor, top   int // positions in visible
	width, height int
	repoW         int // REPO column width before narrowing

	filter    []rune // filter line text
	filtering bool
	keys      listKeys
	help      help.Model
	status    string
	dark      bool

	detail *fetchModel // open fetch view, or nil
}

func newListModel(ctx context.Context, o ListOptions) *listModel {
	m := &listModel{ctx: ctx, opts: o, sortKey: o.Sort, asc: o.Asc, keys: newListKeys(), help: help.New(), dark: true}
	if m.sortKey != "pushed" && !slices.Contains(sortCycle, m.sortKey) {
		m.sortKey = "starred"
	}
	m.help.ShortSeparator = " · "
	m.keys.Open.SetEnabled(o.Load != nil)
	m.keys.Browser.SetEnabled(o.Open != nil)
	m.all = make([]*row, len(o.Repos))
	m.repoW = minRepo
	for i := range o.Repos {
		m.all[i] = newRow(o.Repos[i])
		m.repoW = max(m.repoW, ansi.StringWidth(o.Repos[i].NameWithOwner))
	}
	m.repoW = min(m.repoW, maxRepo)
	m.resort()
	return m
}

func (m *listModel) Init() tea.Cmd { return tea.RequestBackgroundColor }

func (m *listModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.help.SetWidth(max(msg.Width-1, 0))
		m.clampScroll()
	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		m.help.Styles = help.DefaultStyles(m.dark)
	case loadedMsg:
		switch {
		case msg.err != nil:
			m.status = "open: " + msg.err.Error()
		case msg.d == nil:
			m.status = "open: no data"
		default:
			m.status = ""
			m.detail = newFetchModel(m.ctx, msg.d, m.opts.Refresh, m.opts.Open, false, m.dark)
			return m, m.detail.resize(m.width, m.height)
		}
		return m, nil
	}

	if m.detail != nil {
		cmd, back := m.detail.update(msg)
		if back {
			m.closeDetail()
		}
		return m, cmd
	}

	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return m, m.handleKey(msg)
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			m.move(-1)
		case tea.MouseWheelDown:
			m.move(1)
		}
	case tea.PasteMsg:
		if m.filtering {
			sel := m.selectedID()
			m.filter = append(m.filter, []rune(oneLineKeepSpace(msg.Content))...)
			m.refilter(sel)
		}
	case openedMsg:
		if msg.err != nil {
			m.status = "browser: " + msg.err.Error()
		}
	}
	return m, nil
}

func (m *listModel) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	if m.filtering {
		switch {
		case key.Matches(msg, keyCtrlC):
			return tea.Quit
		case key.Matches(msg, keyEnter):
			m.filtering = false
			return nil
		case key.Matches(msg, keyEsc):
			m.clearFilter()
			return nil
		case key.Matches(msg, keyArrow):
			if msg.String() == "up" {
				m.move(-1)
			} else {
				m.move(1)
			}
			return nil
		}
		sel := m.selectedID()
		m.editFilter(msg)
		m.refilter(sel)
		return nil
	}

	m.status = ""
	switch {
	case key.Matches(msg, m.keys.Quit):
		return tea.Quit
	case key.Matches(msg, m.keys.Up):
		m.move(-1)
	case key.Matches(msg, m.keys.Down):
		m.move(1)
	case key.Matches(msg, m.keys.PageUp):
		m.move(-m.bodyHeight())
	case key.Matches(msg, m.keys.PageDown):
		m.move(m.bodyHeight())
	case key.Matches(msg, m.keys.Top):
		m.move(-len(m.visible))
	case key.Matches(msg, m.keys.Bottom):
		m.move(len(m.visible))
	case key.Matches(msg, m.keys.Filter):
		m.filtering = true
		return nil
	case key.Matches(msg, m.keys.Clear):
		if len(m.filter) > 0 {
			m.clearFilter()
		}
	case key.Matches(msg, m.keys.Sort):
		i := slices.Index(sortCycle, m.sortKey)
		m.sortKey = sortCycle[(i+1)%len(sortCycle)]
		m.asc = m.sortKey == "name"
		m.resort()
	case key.Matches(msg, m.keys.Reverse):
		m.asc = !m.asc
		m.resort()
	case key.Matches(msg, m.keys.Open):
		return m.load()
	case key.Matches(msg, m.keys.Browser):
		if r := m.selected(); r != nil {
			return openCmd(m.opts.Open, r.URL)
		}
	case key.Matches(msg, m.keys.Help):
		m.help.ShowAll = !m.help.ShowAll
		m.clampScroll()
	}
	return nil
}

func (m *listModel) load() tea.Cmd {
	r := m.selected()
	if r == nil || m.opts.Load == nil {
		return nil
	}
	repo := *r
	ctx, load := m.ctx, m.opts.Load
	m.status = "loading…"
	return func() tea.Msg {
		d, err := load(ctx, &repo)
		if err == nil && d == nil {
			err = errors.New("no data")
		}
		return loadedMsg{d, err}
	}
}

// closeDetail returns to the table, taking over a refreshed row.
func (m *listModel) closeDetail() {
	d := m.detail.detail
	m.detail = nil
	for i := range m.all {
		if m.all[i].repo.ID == d.Repo.ID && m.all[i].repo.NodeID == d.Repo.NodeID {
			m.all[i] = newRow(d.Repo)
			m.resort()
			return
		}
	}
}

func (m *listModel) clearFilter() {
	sel := m.selectedID()
	m.filtering = false
	m.filter = m.filter[:0]
	m.refilter(sel)
}

// editFilter applies one key press to the filter line: backspace, ctrl+w
// (word), ctrl+u (all), or printable text.
func (m *listModel) editFilter(msg tea.KeyPressMsg) {
	switch msg.Keystroke() {
	case "backspace", "ctrl+h":
		if n := len(m.filter); n > 0 {
			m.filter = m.filter[:n-1]
		}
	case "ctrl+w", "alt+backspace":
		end := len(m.filter)
		for end > 0 && m.filter[end-1] == ' ' {
			end--
		}
		for end > 0 && m.filter[end-1] != ' ' {
			end--
		}
		m.filter = m.filter[:end]
	case "ctrl+u":
		m.filter = m.filter[:0]
	default:
		if msg.Mod&(tea.ModCtrl|tea.ModAlt|tea.ModMeta|tea.ModSuper|tea.ModHyper) == 0 {
			m.filter = append(m.filter, []rune(oneLineKeepSpace(msg.Text))...)
		}
	}
}

// oneLineKeepSpace is sanitize with line breaks turned into spaces.
func oneLineKeepSpace(s string) string {
	return strings.ReplaceAll(sanitize(s), "\n", " ")
}

func (m *listModel) selected() *store.Repo {
	if m.cursor < 0 || m.cursor >= len(m.visible) {
		return nil
	}
	return &m.all[m.visible[m.cursor]].repo
}

func (m *listModel) selectedID() int64 {
	if r := m.selected(); r != nil {
		return r.ID
	}
	return 0
}

// resort sorts every loaded row and reapplies the filter, keeping the selection.
func (m *listModel) resort() {
	sel := m.selectedID()
	sk, asc := m.sortKey, m.asc
	slices.SortStableFunc(m.all, func(a, b *row) int { return compareRows(a, b, sk, asc) })
	m.refilter(sel)
}

// compareRows orders by the sort key, puts missing dates last in either
// direction, and breaks ties by ascending id.
func compareRows(a, b *row, sortKey string, asc bool) int {
	var c int
	switch sortKey {
	case "stars":
		c = cmp.Compare(a.repo.StargazerCount, b.repo.StargazerCount)
	case "name":
		c = strings.Compare(a.name, b.name)
	default:
		x, y := sortDate(&a.repo, sortKey), sortDate(&b.repo, sortKey)
		switch {
		case x == "" && y != "":
			return 1
		case x != "" && y == "":
			return -1
		}
		c = strings.Compare(x, y)
	}
	if !asc {
		c = -c
	}
	if c != 0 {
		return c
	}
	return cmp.Compare(a.repo.ID, b.repo.ID)
}

func sortDate(r *store.Repo, sortKey string) string {
	switch sortKey {
	case "commit":
		if r.LastCommitAt != nil {
			return *r.LastCommitAt
		}
		return deref(r.PushedAt)
	case "pushed":
		return deref(r.PushedAt)
	default:
		return r.StarredAt
	}
}

func (m *listModel) refilter(sel int64) {
	q := strings.ToLower(strings.TrimSpace(string(m.filter)))
	m.visible = m.visible[:0]
	m.cursor = 0
	for i := range m.all {
		if q != "" && !strings.Contains(m.all[i].hay, q) {
			continue
		}
		if m.all[i].repo.ID == sel {
			m.cursor = len(m.visible)
		}
		m.visible = append(m.visible, i)
	}
	m.clampScroll()
}

func (m *listModel) move(n int) {
	m.cursor = max(min(m.cursor+n, len(m.visible)-1), 0)
	m.clampScroll()
}

// bodyHeight is the number of table rows on screen.
func (m *listModel) bodyHeight() int {
	return max(m.height-3-strings.Count(m.helpView(), "\n")-1, 1)
}

func (m *listModel) clampScroll() {
	h := m.bodyHeight()
	if m.cursor < m.top {
		m.top = m.cursor
	}
	if m.cursor >= m.top+h {
		m.top = m.cursor - h + 1
	}
	m.top = max(min(m.top, len(m.visible)-h), 0)
}

func (m *listModel) View() tea.View {
	if m.detail != nil {
		return newView(m.detail.render())
	}
	return newView(m.render())
}

type column struct {
	title string
	width int
	cell  func(r *store.Repo) string
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// columns lays out the table for the current width. Below 100 columns STARRED
// goes, then DOMAIN and CATEGORY while DESCRIPTION would be narrower than
// minDesc; REPO shrinks last. DESCRIPTION takes what is left.
func (m *listModel) columns() []column {
	cols := []column{
		{"REPO", m.repoW, func(r *store.Repo) string { return r.NameWithOwner }},
		{"★", 6, func(r *store.Repo) string { return compact(r.StargazerCount) }},
		{"LANG", 10, func(r *store.Repo) string { return orDash(deref(r.PrimaryLanguage)) }},
		{"ACTIVITY", 10, func(r *store.Repo) string { return r.Activity }},
		{"CATEGORY", 12, func(r *store.Repo) string { return orDash(deref(r.PrimaryCategory)) }},
		{"DOMAIN", 12, func(r *store.Repo) string { return orDash(deref(r.PrimaryDomain)) }},
		{"STARRED", 10, func(r *store.Repo) string { return dayOf(r.StarredAt) }},
	}
	rest := func() int {
		w := m.width - 1
		for _, c := range cols {
			w -= c.width + colGap
		}
		return w
	}
	drop := func(title string) {
		cols = slices.DeleteFunc(cols, func(c column) bool { return c.title == title })
	}
	if m.width < 100 {
		drop("STARRED")
		for _, t := range []string{"DOMAIN", "CATEGORY"} {
			if rest() < minDesc {
				drop(t)
			}
		}
	}
	if d := rest(); d < minDesc {
		cols[0].width = max(cols[0].width-(minDesc-d), minRepo)
	}
	if d := rest(); d > 0 {
		cols = append(cols, column{"DESCRIPTION", d, func(r *store.Repo) string { return oneLine(deref(r.Description)) }})
	}
	return cols
}

func (m *listModel) helpView() string {
	return m.help.View(m.keys)
}

func (m *listModel) render() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	w := m.width
	lines := make([]string, 0, m.height)

	arrow := "▼"
	if m.asc {
		arrow = "▲"
	}
	header := m.opts.Header
	if header == "" {
		header = "gh stars"
	}
	noun := " repositories"
	if len(m.all) == 1 {
		noun = " repository"
	}
	lines = append(lines, styleBold.Render(fit(" "+header+" · "+grouped(len(m.all))+noun+" · sort: "+m.sortKey+" "+arrow, w)))

	cols := m.columns()
	var hb strings.Builder
	hb.WriteByte(' ')
	for i, c := range cols {
		if i > 0 {
			hb.WriteString(strings.Repeat(" ", colGap))
		}
		hb.WriteString(fit(c.title, c.width))
	}
	lines = append(lines, styleBold.Render(fit(hb.String(), w)))

	h := m.bodyHeight()
	switch {
	case len(m.visible) == 0 && len(m.all) == 0:
		lines = append(lines, styleDim.Render(" No starred repositories."))
	case len(m.visible) == 0:
		lines = append(lines, styleDim.Render(" No repositories match the filter."))
	}
	for i := m.top; i < len(m.visible) && i < m.top+h; i++ {
		lines = append(lines, m.renderRow(cols, &m.all[m.visible[i]].repo, i == m.cursor))
	}
	for len(lines) < 2+h {
		lines = append(lines, "")
	}

	left := ""
	switch {
	case m.filtering || len(m.filter) > 0:
		left = " / filter: " + oneLine(string(m.filter))
		if m.filtering {
			left += "█"
		}
	case m.status != "":
		left = " " + m.status
	}
	lines = append(lines, spread(left, grouped(len(m.visible))+" of "+grouped(len(m.all))+" ", w))
	for _, l := range strings.Split(m.helpView(), "\n") {
		lines = append(lines, " "+l)
	}
	return strings.Join(lines, "\n")
}

func (m *listModel) renderRow(cols []column, r *store.Repo, selected bool) string {
	var b strings.Builder
	for i, c := range cols {
		if i > 0 {
			b.WriteString(strings.Repeat(" ", colGap))
		}
		cell := fit(oneLine(c.cell(r)), c.width)
		if c.title == "DESCRIPTION" && !selected {
			cell = styleDim.Render(cell)
		}
		b.WriteString(cell)
	}
	if selected {
		return "▌" + styleSel.Render(b.String())
	}
	return " " + b.String()
}
