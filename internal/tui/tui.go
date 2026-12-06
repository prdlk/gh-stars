// Package tui holds the interactive views of `gh stars list` and `gh stars fetch`.
package tui

import (
	"context"
	"io"
	"strconv"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/prdlk/gh-stars/internal/store"
)

// Detail is everything the fetch view shows.
type Detail struct {
	Repo       store.Repo // Categories and Domains already loaded
	Readme     string     // raw README text; "" when none
	ReadmePath string     // e.g. "README.md"; "" when unknown
	Starred    bool
}

// ListOptions configures RunList.
type ListOptions struct {
	Header  string       // e.g. "gh stars · prdlk@github.com"
	Repos   []store.Repo // all loaded rows, labels loaded
	Sort    string       // "starred"|"stars"|"commit"|"pushed"|"name"; header shows it with ▲/▼
	Asc     bool
	Load    func(ctx context.Context, r *store.Repo) (*Detail, error) // enter: open fetch view (local DB, no network)
	Refresh func(ctx context.Context, d *Detail) (*Detail, error)     // `r` in fetch view (network); may be nil → key disabled
	Open    func(url string) error                                    // `o` key; may be nil
}

// RunList shows the scrolling repository table until the user quits.
func RunList(ctx context.Context, in io.Reader, out io.Writer, o ListOptions) error {
	_, err := tea.NewProgram(newListModel(ctx, o), programOptions(ctx, in, out)...).Run()
	return runErr(ctx, err)
}

// FetchOptions configures RunFetch.
type FetchOptions struct {
	Refresh func(ctx context.Context, d *Detail) (*Detail, error)
	Open    func(url string) error
}

// RunFetch shows one repository; q/esc quits.
func RunFetch(ctx context.Context, in io.Reader, out io.Writer, d *Detail, o FetchOptions) error {
	m := &fetchRoot{newFetchModel(ctx, d, o.Refresh, o.Open, true, true)}
	_, err := tea.NewProgram(m, programOptions(ctx, in, out)...).Run()
	return runErr(ctx, err)
}

func programOptions(ctx context.Context, in io.Reader, out io.Writer) []tea.ProgramOption {
	return []tea.ProgramOption{tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out)}
}

// runErr reports a cancelled context as itself rather than as a killed program.
func runErr(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func newView(content string) tea.View {
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

// openedMsg reports the result of the Open callback.
type openedMsg struct{ err error }

func openCmd(open func(string) error, url string) tea.Cmd {
	if open == nil || url == "" {
		return nil
	}
	return func() tea.Msg { return openedMsg{open(url)} }
}

// genSeq numbers README contents across every fetch view, so a render that
// finishes after its view was closed or its content replaced is dropped.
var genSeq atomic.Uint64

var (
	styleBold   = lipgloss.NewStyle().Bold(true)
	styleDim    = lipgloss.NewStyle().Faint(true)
	styleSel    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	styleBorder = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
)

// fit truncates s to w cells with an ellipsis and pads it with spaces to w.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	if n := ansi.StringWidth(s); n < w {
		s += strings.Repeat(" ", w-n)
	}
	return s
}

// spread puts left and right on one line of width w, truncating left first.
func spread(left, right string, w int) string {
	rw := ansi.StringWidth(right)
	if rw >= w {
		return ansi.Truncate(right, w, "…")
	}
	return fit(left, w-rw) + right
}

// grouped formats n with thousands separators: 2,599.
func grouped(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// compact formats a star count in at most 6 cells: 812, 1.2k, 19.0k, 350.0k, 1.2M.
func compact(n int) string {
	switch {
	case n < 1000:
		return strconv.Itoa(n)
	case n < 999_950:
		return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + "k"
	default:
		return strconv.FormatFloat(float64(n)/1_000_000, 'f', 1, 64) + "M"
	}
}

// day returns the YYYY-MM-DD part of an RFC 3339 time, or "" for nil.
func day(s *string) string {
	if s == nil {
		return ""
	}
	return dayOf(*s)
}

func dayOf(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// sanitize makes repository text safe to print: tabs become spaces, carriage
// returns become line breaks, and every other control character (including
// ESC, so no escape sequence from GitHub reaches the terminal) is dropped.
func sanitize(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}

// oneLine is sanitize with line breaks folded into single spaces.
func oneLine(s string) string {
	return strings.Join(strings.Fields(sanitize(s)), " ")
}
