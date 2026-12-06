package cli

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/search"
	"github.com/prdlk/gh-stars/internal/store"
)

func addFilterFlags(cmd *cobra.Command, f *search.Filters) {
	fl := cmd.Flags()
	fl.StringVar(&f.Owner, "owner", "", "Only repositories of this `owner`")
	fl.StringVar(&f.Lang, "lang", "", "Only this primary `language`")
	fl.StringArrayVar(&f.Topics, "topic", nil, "Only repositories with this `topic` (repeatable)")
	fl.StringVar(&f.Category, "category", "", "Only this `category` slug, or \"unclassified\"")
	fl.StringVar(&f.Domain, "domain", "", "Only this `domain` slug, or \"unclassified\"")
	fl.StringVar(&f.License, "license", "", "Only this SPDX `license`, or \"none\"")
	fl.StringVar(&f.Activity, "activity", "", "Only this `activity`: "+strings.Join(search.Activities, ", "))
	fl.StringVar(&f.StarredAfter, "starred-after", "", "Starred on or after `date` (YYYY-MM-DD or RFC 3339)")
	fl.StringVar(&f.StarredBefore, "starred-before", "", "Starred before `date`")
	fl.StringVar(&f.PushedAfter, "pushed-after", "", "Pushed on or after `date`")
	fl.IntVar(&f.MinStars, "min-stars", 0, "At least `n` stargazers")
	fl.BoolVar(&f.IncludeUnstarred, "include-unstarred", false, "Include repositories you no longer star")
}

// tsvColumns are the default pipe columns of list; query replaces the last two.
var listTSV = []string{"name_with_owner", "stargazer_count", "primary_language", "activity", "primary_category",
	"primary_domain", "starred_at", "description"}
var queryTSV = []string{"name_with_owner", "stargazer_count", "primary_language", "activity", "primary_category",
	"primary_domain", "score", "snippet"}

func needsLabels(fs []field) bool { return hasField(fs, "categories") || hasField(fs, "domains") }

func scalar(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case float64:
		return strconv.FormatFloat(x, 'f', 4, 64)
	case bool:
		return strconv.FormatBool(x)
	case []string:
		return strings.Join(x, ";")
	case []store.Lang:
		parts := make([]string, len(x))
		for i, l := range x {
			parts[i] = l.Name
		}
		return strings.Join(parts, ";")
	}
	return fmt.Sprint(v)
}

func writeTSV(w io.Writer, items []store.Repo, fs []field) error {
	for i := range items {
		vals := make([]string, len(fs))
		for j, f := range fs {
			vals[j] = clean(scalar(f.get(&items[i])))
		}
		if _, err := fmt.Fprintln(w, strings.Join(vals, "\t")); err != nil {
			return err
		}
	}
	return nil
}

func writeCSV(w io.Writer, items []store.Repo, fs []field) error {
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	head := make([]string, len(fs))
	for i, f := range fs {
		head[i] = f.name
	}
	if err := cw.Write(head); err != nil {
		return err
	}
	for i := range items {
		row := make([]string, len(fs))
		for j, f := range fs {
			row[j] = scalar(f.get(&items[i]))
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func pageJSON(p *search.Page, offset int, fs []field, query bool) obj {
	items := make([]obj, len(p.Items))
	for i := range p.Items {
		items[i] = itemObj(&p.Items[i], fs)
	}
	o := obj{{"schema_version", schemaVersion}}
	if query {
		o = append(o, kv{"query_mode", p.Mode})
		if p.Error != "" {
			o = append(o, kv{"query_error", p.Error})
		}
	}
	return append(o, kv{"total", p.Total}, kv{"count", len(p.Items)}, kv{"offset", offset}, kv{"items", items})
}

func pickFields(names []string, query bool) []field {
	fs, _ := resolveFields(strings.Join(names, ","), query)
	return fs
}

func newListCmd(s *ioStreams) *cobra.Command {
	var (
		f          search.Filters
		sortField  string
		asc, dec   bool
		limit, off int
		csvOut     bool
		fieldsSpec string
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "Browse starred repositories",
		Long: `List starred repositories from the local database, newest star first.

On a terminal this opens an interactive table. Piped, it prints tab-separated
rows: name_with_owner, stargazer_count, primary_language, activity,
primary_category, primary_domain, starred_at, description.`,
		Args: usageArgs(0),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			fs, err := resolveFields(fieldsSpec, false)
			if err != nil {
				return err
			}
			if asc && dec {
				return apperr.New(apperr.Usage, "--asc and --dec cannot be combined.")
			}
			ascending := asc || (!dec && sortField == "name")
			if limit < 0 || off < 0 {
				return apperr.New(apperr.Usage, "--limit and --offset must not be negative.")
			}
			db, acct, err := openRead(ctx)
			if err != nil {
				return err
			}
			defer db.Close()
			tui := s.tui() && !csvOut
			lim := limit
			if tui && !cmd.Flags().Changed("limit") {
				lim = 0
			}
			p, err := search.List(ctx, db, f, sortField, ascending, lim, off)
			if err != nil {
				return err
			}
			if tui || needsLabels(fs) {
				if err := db.LoadLabels(ctx, p.Items); err != nil {
					return err
				}
			}
			switch {
			case s.jsonOut:
				return s.emitJSON(pageJSON(p, off, fs, false))
			case csvOut:
				return writeCSV(s.out, p.Items, fs)
			case tui:
				return runListTUI(ctx, s, db, acct, p, sortField, ascending)
			}
			if !cmd.Flags().Changed("fields") {
				fs = pickFields(listTSV, false)
			}
			return writeTSV(s.out, p.Items, fs)
		}),
	}
	addFilterFlags(cmd, &f)
	fl := cmd.Flags()
	fl.StringVar(&sortField, "sort", "starred", "Sort by `field`: "+strings.Join(search.Sorts, ", "))
	fl.BoolVar(&asc, "asc", false, "Ascending order")
	fl.BoolVar(&dec, "dec", false, "Descending order (default, except for --sort name)")
	fl.BoolVar(&dec, "desc", false, "Alias of --dec")
	fl.IntVar(&limit, "limit", 50, "Maximum number of `rows`")
	fl.IntVar(&off, "offset", 0, "Skip `n` rows")
	fl.BoolVar(&csvOut, "csv", false, "Output CSV with a header row")
	fl.StringVar(&fieldsSpec, "fields", "", "Comma-separated `fields` for --json and --csv, or \"all\"")
	return cmd
}

func newQueryCmd(s *ioStreams) *cobra.Command {
	var (
		f          search.Filters
		limit, off int
		fieldsSpec string
	)
	cmd := &cobra.Command{
		Use:   "query [<text>]",
		Short: "Full-text search over name, description, topics and README",
		Long: `Search starred repositories, ranked by bm25 over name, description, topics
and README. <text> is an FTS5 expression: terms, "phrases", AND, OR, NOT,
prefix*, NEAR(a b, 5), and column filters such as topics:wasm. Text that is not
valid FTS5 runs again as quoted terms; JSON reports query_mode "literal".

<text> may be left out when at least one filter is given.`,
		Args: usageArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			text := ""
			if len(args) == 1 {
				text = args[0]
			}
			if strings.TrimSpace(text) == "" && f.Empty() {
				return apperr.New(apperr.Usage, "Give query text, a filter, or both.").WithHint("Example: gh stars query 'wasm runtime' --lang rust")
			}
			if limit < 1 || limit > 1000 {
				return apperr.New(apperr.Usage, "--limit must be between 1 and 1000.")
			}
			if off < 0 {
				return apperr.New(apperr.Usage, "--offset must not be negative.")
			}
			fs, err := resolveFields(fieldsSpec, true)
			if err != nil {
				return err
			}
			if !s.jsonOut && !cmd.Flags().Changed("fields") {
				fs = pickFields(queryTSV, true)
			}
			db, _, err := openRead(ctx)
			if err != nil {
				return err
			}
			defer db.Close()
			p, err := search.Query(ctx, db, text, f, limit, off, hasField(fs, "snippet") || (s.outTTY && !s.jsonOut))
			if err != nil {
				return err
			}
			if needsLabels(fs) {
				if err := db.LoadLabels(ctx, p.Items); err != nil {
					return err
				}
			}
			switch {
			case s.jsonOut:
				return s.emitJSON(pageJSON(p, off, fs, true))
			case s.outTTY:
				return printQueryTable(s, p)
			}
			return writeTSV(s.out, p.Items, fs)
		}),
	}
	addFilterFlags(cmd, &f)
	fl := cmd.Flags()
	fl.IntVar(&limit, "limit", 20, "Maximum number of `results` (1-1000)")
	fl.IntVar(&off, "offset", 0, "Skip `n` results")
	fl.StringVar(&fieldsSpec, "fields", "", "Comma-separated `fields` for --json, or \"all\"")
	return cmd
}

// compact formats a count as 812, 19.0k or 1.2M.
func compact(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return strconv.Itoa(n)
}

func fit(s string, w int) string {
	if utf8.RuneCountInString(s) <= w {
		return s + strings.Repeat(" ", w-utf8.RuneCountInString(s))
	}
	if w <= 1 {
		return string([]rune(s)[:w])
	}
	return string([]rune(s)[:w-1]) + "…"
}

func printQueryTable(s *ioStreams, p *search.Page) error {
	width := 100
	if s.termSize != nil {
		if w, _, err := s.termSize(); err == nil && w > 0 {
			width = w
		}
	}
	bold, dim, reset := "", "", ""
	if s.color {
		bold, dim, reset = "\x1b[1m", "\x1b[2m", "\x1b[0m"
	}
	cols := []struct {
		head string
		w    int
	}{{"REPO", 0}, {"★", 6}, {"LANG", 12}, {"ACTIVITY", 10}, {"CATEGORY", 12}, {"DOMAIN", 16}}
	rest := width - 6 - 12 - 10 - 12 - 16 - 5
	cols[0].w = max(20, rest)
	var b strings.Builder
	for i, c := range cols {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(fit(c.head, c.w))
	}
	fmt.Fprintln(s.out, bold+strings.TrimRight(b.String(), " ")+reset)
	for i := range p.Items {
		r := &p.Items[i]
		vals := []string{r.NameWithOwner, compact(r.StargazerCount), str(r.PrimaryLanguage), r.Activity,
			str(r.PrimaryCategory), str(r.PrimaryDomain)}
		b.Reset()
		for j, c := range cols {
			if j > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(fit(vals[j], c.w))
		}
		fmt.Fprintln(s.out, strings.TrimRight(b.String(), " "))
		if r.Snippet != nil && *r.Snippet != "" {
			snip := "  " + fit(*r.Snippet, max(10, width-3))
			snip = strings.TrimRight(snip, " ")
			snip = strings.NewReplacer("«", reset+bold, "»", reset+dim).Replace(snip)
			fmt.Fprintln(s.out, dim+snip+reset)
		}
	}
	mode := p.Mode
	if mode == "none" {
		mode = "filters"
	}
	fmt.Fprintf(s.out, "%d of %s (%s)\n", len(p.Items), plural(p.Total, "match", "matches"), mode)
	return nil
}
