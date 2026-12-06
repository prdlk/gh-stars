package tui

import (
	"context"
	"flag"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/prdlk/gh-stars/internal/store"
)

var update = flag.Bool("update", false, "rewrite golden files")

var sizes = []struct{ w, h int }{{80, 24}, {120, 40}, {60, 20}}

func fixtureRepos() []store.Repo {
	return []store.Repo{
		{
			ID: 1, NodeID: "R_1", NameWithOwner: "charmbracelet/bubbletea", Owner: "charmbracelet", Name: "bubbletea",
			URL: "https://github.com/charmbracelet/bubbletea", Description: new("A powerful little TUI framework 🏗"),
			HomepageURL: new("https://charm.land/"), StarredAt: "2026-11-12T08:00:00Z", StargazerCount: 28100, ForkCount: 812,
			PrimaryLanguage: new("Go"), LanguagesJSON: `[{"name":"Go","bytes":990},{"name":"Shell","bytes":10}]`,
			TopicsText: "tui terminal go", LicenseSPDX: new("MIT"), LastCommitAt: new("2026-12-01T10:00:00Z"),
			PushedAt: new("2026-12-02T10:00:00Z"), ReleaseTag: new("v2.2.0"), ReleaseAt: new("2026-11-20T00:00:00Z"),
			PrimaryCategory: new("framework"), PrimaryDomain: new("terminal"), Activity: "active",
			Categories: []string{"framework", "library"}, Domains: []string{"terminal"},
		},
		{
			ID: 2, NodeID: "R_2", NameWithOwner: "wasmerio/wasmer", Owner: "wasmerio", Name: "wasmer",
			URL:         "https://github.com/wasmerio/wasmer",
			Description: new("The leading WebAssembly runtime supporting WASI and Emscripten"),
			HomepageURL: new("https://wasmer.io"), StarredAt: "2026-11-30T12:00:00Z", StargazerCount: 19012, ForkCount: 812,
			PrimaryLanguage: new("Rust"), LanguagesJSON: `[{"name":"Rust","bytes":910},{"name":"C","bytes":40},{"name":"Makefile","bytes":3}]`,
			TopicsText: "wasm runtime webassembly", LicenseSPDX: new("MIT"), LastCommitAt: new("2026-12-03T00:00:00Z"),
			PushedAt: new("2026-12-03T00:00:00Z"), ReleaseTag: new("v6.1.0"), ReleaseAt: new("2026-11-20T00:00:00Z"),
			PrimaryCategory: new("cli-tool"), PrimaryDomain: new("programming-languages"), Activity: "active",
			Categories: []string{"cli-tool"}, Domains: []string{"programming-languages", "systems"},
		},
		{
			ID: 3, NodeID: "R_3", NameWithOwner: "tokio-rs/tokio", Owner: "tokio-rs", Name: "tokio",
			URL: "https://github.com/tokio-rs/tokio", Description: new("A runtime for writing reliable asynchronous applications with Rust."),
			StarredAt: "2026-11-12T08:00:00Z", StargazerCount: 28100, ForkCount: 2500,
			PrimaryLanguage: new("Rust"), LanguagesJSON: `[{"name":"Rust","bytes":100}]`, TopicsText: "async rust",
			LicenseSPDX: new("MIT"), LastCommitAt: new("2026-09-01T00:00:00Z"), PushedAt: new("2026-09-01T00:00:00Z"),
			PrimaryCategory: new("library"), PrimaryDomain: new("systems"), Activity: "maintained",
			Categories: []string{"library"}, Domains: []string{"systems"},
		},
		{
			ID: 4, NodeID: "R_4", NameWithOwner: "andrewyng/openworker", Owner: "andrewyng", Name: "openworker",
			URL: "https://github.com/andrewyng/openworker", Description: new("Open-source agent that works\tacross\napps"),
			StarredAt: "2026-12-04T09:00:00Z", StargazerCount: 20700, ForkCount: 1300,
			PrimaryLanguage: new("Python"), LanguagesJSON: `[{"name":"Python","bytes":500}]`, TopicsText: "ai-agents llm",
			LastCommitAt: new("2026-12-04T00:00:00Z"), PushedAt: new("2026-12-04T00:00:00Z"),
			PrimaryCategory: new("framework"), PrimaryDomain: new("ai-agents"), Activity: "active",
			Categories: []string{"framework"}, Domains: []string{"ai-agents", "llm"},
		},
		{
			ID: 5, NodeID: "R_5", NameWithOwner: "someone/dotfiles", Owner: "someone", Name: "dotfiles",
			URL: "https://github.com/someone/dotfiles", StarredAt: "2025-01-02T00:00:00Z", StargazerCount: 3,
			LanguagesJSON: "[]", Activity: "unknown",
		},
		{
			ID: 6, NodeID: "R_6", NameWithOwner: "sindresorhus/awesome", Owner: "sindresorhus", Name: "awesome",
			URL: "https://github.com/sindresorhus/awesome", Description: new("😎 Awesome lists about all kinds of interesting topics"),
			StarredAt: "2026-06-01T00:00:00Z", StargazerCount: 350123, ForkCount: 29000, LanguagesJSON: "[]",
			TopicsText: "awesome lists", LicenseSPDX: new("CC0-1.0"), PushedAt: new("2026-11-28T00:00:00Z"),
			PrimaryCategory: new("awesome-list"), PrimaryDomain: new("other"), Activity: "active",
			Categories: []string{"awesome-list"}, Domains: []string{"other"},
		},
	}
}

const fixtureReadme = "# Wasmer\n\nWasmer is a fast and secure WebAssembly runtime that enables lightweight containers.\n\n" +
	"## Install\n\n\tcurl https://get.wasmer.io -sSfL | sh\n\n\x1b[31mno escape\x1b[0m\r\nline two\n"

func fixtureDetail() *Detail {
	return &Detail{Repo: fixtureRepos()[1], Readme: fixtureReadme, ReadmePath: "README.md", Starred: true}
}

func press(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func send(t *testing.T, m tea.Model, msgs ...tea.Msg) tea.Model {
	t.Helper()
	for _, msg := range msgs {
		m, _ = m.Update(msg)
	}
	return m
}

func typed(s string) []tea.Msg {
	out := make([]tea.Msg, 0, len(s))
	for _, r := range s {
		out = append(out, press(string(r)))
	}
	return out
}

// screen returns the view without ANSI sequences or trailing blanks.
func screen(m tea.Model) string {
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n") + "\n"
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from golden file\n--- got ---\n%s--- want ---\n%s", name, got, want)
	}
}

func checkSize(t *testing.T, name, got string, w, h int) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != h {
		t.Errorf("%s: %d lines, want %d", name, len(lines), h)
	}
	for i, l := range lines {
		if n := ansi.StringWidth(l); n > w {
			t.Errorf("%s: line %d is %d cells wide, limit %d: %q", name, i+1, n, w, l)
		}
	}
}

func TestListGolden(t *testing.T) {
	for _, sz := range sizes {
		t.Run(fmt.Sprintf("%dx%d", sz.w, sz.h), func(t *testing.T) {
			suffix := fmt.Sprintf("_%dx%d", sz.w, sz.h)
			var m tea.Model = newListModel(context.Background(), ListOptions{
				Header: "gh stars · prdlk@github.com", Repos: fixtureRepos(), Sort: "starred",
			})
			m = send(t, m, tea.WindowSizeMsg{Width: sz.w, Height: sz.h}, press("down"))
			got := screen(m)
			checkSize(t, "list", got, sz.w, sz.h)
			golden(t, "list"+suffix, got)

			m = send(t, m, press("s"))
			got = screen(m)
			checkSize(t, "list_sort", got, sz.w, sz.h)
			golden(t, "list_sort"+suffix, got)

			m = send(t, m, append(append([]tea.Msg{press("/")}, typed("RUST")...), press("enter"))...)
			got = screen(m)
			checkSize(t, "list_filter", got, sz.w, sz.h)
			golden(t, "list_filter"+suffix, got)
		})
	}
}

func TestFetchGolden(t *testing.T) {
	for _, sz := range sizes {
		t.Run(fmt.Sprintf("%dx%d", sz.w, sz.h), func(t *testing.T) {
			m := &fetchRoot{newFetchModel(context.Background(), fixtureDetail(), nil, nil, true, true)}
			send(t, m, tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
			if strings.Contains(m.View().Content, "\x1b[31m") {
				t.Error("README escape sequence reached the screen")
			}
			got := screen(m)
			checkSize(t, "fetch", got, sz.w, sz.h)
			golden(t, fmt.Sprintf("fetch_%dx%d", sz.w, sz.h), got)
		})
	}
}

func TestFetchRenderCache(t *testing.T) {
	f := newFetchModel(context.Background(), fixtureDetail(), nil, nil, true, true)
	cmd, _ := f.update(tea.WindowSizeMsg{Width: 120, Height: 40})
	if cmd == nil {
		t.Fatal("no render requested on first size")
	}
	raw := f.vp.GetContent()
	msg, ok := cmd().(renderedMsg)
	if !ok || msg.err != nil || msg.out == "" {
		t.Fatalf("render failed: %+v", msg)
	}
	f.update(msg)
	if f.vp.GetContent() == raw {
		t.Fatal("rendered README did not replace the raw text")
	}
	if cmd, _ := f.update(tea.WindowSizeMsg{Width: 120, Height: 30}); cmd != nil {
		t.Error("same width rendered again")
	}
	if cmd, _ := f.update(tea.WindowSizeMsg{Width: 100, Height: 30}); cmd == nil {
		t.Error("new width not rendered")
	}
	if cmd, _ := f.update(tea.WindowSizeMsg{Width: 120, Height: 30}); cmd != nil {
		t.Error("cached width rendered again")
	}
	f.update(msg) // stale after a style change below must be ignored
	cmd, _ = f.update(tea.BackgroundColorMsg{Color: color.White})
	if cmd == nil || f.style() != "light" {
		t.Fatalf("light background: style %s, cmd %v", f.style(), cmd != nil)
	}
	before := f.vp.GetContent()
	f.update(msg)
	if f.vp.GetContent() != before {
		t.Error("render for the old style was applied")
	}
}

func visibleIDs(m *listModel) []int64 {
	ids := make([]int64, len(m.visible))
	for i, v := range m.visible {
		ids[i] = m.all[v].repo.ID
	}
	return ids
}

func TestListSortStableAndNullsLast(t *testing.T) {
	repos := []store.Repo{
		{ID: 5, NameWithOwner: "e/e", StarredAt: "2026-01-01T00:00:00Z", StargazerCount: 10},
		{ID: 2, NameWithOwner: "b/b", StarredAt: "2026-01-01T00:00:00Z", StargazerCount: 10, LastCommitAt: new("2026-03-01T00:00:00Z")},
		{ID: 4, NameWithOwner: "d/d", StarredAt: "2026-02-01T00:00:00Z", StargazerCount: 30, PushedAt: new("2026-03-01T00:00:00Z")},
		{ID: 1, NameWithOwner: "A/a", StarredAt: "2026-01-01T00:00:00Z", StargazerCount: 10},
		{ID: 3, NameWithOwner: "c/c", StarredAt: "2026-02-01T00:00:00Z", StargazerCount: 20, LastCommitAt: new("2026-04-01T00:00:00Z")},
	}
	cases := []struct {
		sort string
		asc  bool
		want []int64
	}{
		{"starred", false, []int64{3, 4, 1, 2, 5}},
		{"starred", true, []int64{1, 2, 5, 3, 4}},
		{"stars", false, []int64{4, 3, 1, 2, 5}},
		{"commit", false, []int64{3, 2, 4, 1, 5}}, // 2 and 4 tie (commit vs pushed fallback); no date last
		{"commit", true, []int64{2, 4, 3, 1, 5}},
		{"pushed", true, []int64{4, 1, 2, 3, 5}},
		{"name", true, []int64{1, 2, 3, 4, 5}},
	}
	for _, c := range cases {
		m := newListModel(context.Background(), ListOptions{Repos: repos, Sort: c.sort, Asc: c.asc})
		if got := visibleIDs(m); !slices.Equal(got, c.want) {
			t.Errorf("sort %s asc=%v: got %v, want %v", c.sort, c.asc, got, c.want)
		}
	}
}

func TestListOpenAndBack(t *testing.T) {
	var loaded int64
	m := newListModel(context.Background(), ListOptions{
		Repos: fixtureRepos(),
		Load: func(_ context.Context, r *store.Repo) (*Detail, error) {
			loaded = r.ID
			return &Detail{Repo: *r, Readme: "hello from the readme", ReadmePath: "README.md", Starred: true}, nil
		},
	})
	send(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	before := screen(m)
	_, cmd := m.Update(press("enter"))
	if cmd == nil {
		t.Fatal("enter returned no command")
	}
	send(t, m, cmd())
	if loaded != 4 {
		t.Fatalf("loaded repo %d, want 4 (newest star)", loaded)
	}
	got := screen(m)
	if !strings.Contains(got, "andrewyng/openworker") || !strings.Contains(got, "hello from the readme") ||
		!strings.Contains(got, "q back") {
		t.Fatalf("fetch view not shown:\n%s", got)
	}
	send(t, m, press("q"))
	if after := screen(m); after != before {
		t.Fatalf("q did not return to the list:\n%s", after)
	}
}
