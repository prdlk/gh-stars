package store

import (
	"context"
	"sort"
	"strconv"

	"github.com/prdlk/gh-stars/internal/clock"
)

// Axis names.
const (
	AxisCategory = "category"
	AxisDomain   = "domain"
)

// VocabEntry is one slug of the controlled vocabulary.
type VocabEntry struct {
	Axis       string
	Slug       string
	Definition string
	Status     string
	Source     string
}

// Seed is vocab_version 1 (PLAN.md section 6).
var Seed = []VocabEntry{
	{Axis: AxisCategory, Slug: "library", Definition: "Code that other programs import: packages, SDKs, bindings."},
	{Axis: AxisCategory, Slug: "framework", Definition: "Structure that an application is built inside: web, app, agent or game frameworks."},
	{Axis: AxisCategory, Slug: "cli-tool", Definition: "A program used from the command line or as a terminal UI."},
	{Axis: AxisCategory, Slug: "application", Definition: "A program for end users with a graphical or web interface."},
	{Axis: AxisCategory, Slug: "service", Definition: "Software that runs as a server or daemon: databases, APIs, self-hosted platforms."},
	{Axis: AxisCategory, Slug: "plugin", Definition: "An extension for a host program: editor, browser, CI action, shell, gh, MCP server."},
	{Axis: AxisCategory, Slug: "template", Definition: "A starter, boilerplate or scaffold meant to be copied."},
	{Axis: AxisCategory, Slug: "awesome-list", Definition: "A curated list of links."},
	{Axis: AxisCategory, Slug: "learning", Definition: "Tutorials, courses, books, examples, interview preparation."},
	{Axis: AxisCategory, Slug: "dataset", Definition: "Data published for use by others."},
	{Axis: AxisCategory, Slug: "model", Definition: "Machine-learning weights, or the reference code released with them."},
	{Axis: AxisCategory, Slug: "dotfiles", Definition: "Personal configuration for a machine or a tool."},
	{Axis: AxisCategory, Slug: "spec", Definition: "A standard, protocol, RFC or documentation-only repository."},
	{Axis: AxisCategory, Slug: "other", Definition: "None of the categories fits."},

	{Axis: AxisDomain, Slug: "ai-agents", Definition: "Agent frameworks, coding agents, tool use, MCP."},
	{Axis: AxisDomain, Slug: "llm", Definition: "Language models: inference, prompting, retrieval, evaluation, fine-tuning."},
	{Axis: AxisDomain, Slug: "machine-learning", Definition: "Training and data science outside language models: vision, audio, classic ML."},
	{Axis: AxisDomain, Slug: "web-frontend", Definition: "Browser UI: components, CSS, frontend frameworks."},
	{Axis: AxisDomain, Slug: "web-backend", Definition: "HTTP servers, API frameworks, backend platforms."},
	{Axis: AxisDomain, Slug: "mobile", Definition: "iOS and Android."},
	{Axis: AxisDomain, Slug: "desktop", Definition: "Desktop applications and window systems."},
	{Axis: AxisDomain, Slug: "terminal", Definition: "Shells, terminal emulators, TUI toolkits, command-line experience."},
	{Axis: AxisDomain, Slug: "developer-tools", Definition: "Editors, build, test, lint, version control, code generation."},
	{Axis: AxisDomain, Slug: "devops", Definition: "CI/CD, containers, Kubernetes, infrastructure as code, deployment."},
	{Axis: AxisDomain, Slug: "cloud", Definition: "Cloud provider tooling and serverless platforms."},
	{Axis: AxisDomain, Slug: "databases", Definition: "Database engines, drivers, ORMs, migrations, search engines."},
	{Axis: AxisDomain, Slug: "data-engineering", Definition: "Pipelines, streaming, analytics, scraping."},
	{Axis: AxisDomain, Slug: "security", Definition: "Offensive and defensive security, cryptography, secrets."},
	{Axis: AxisDomain, Slug: "identity", Definition: "Authentication, authorization, SSO, passkeys."},
	{Axis: AxisDomain, Slug: "networking", Definition: "Protocols, proxies, VPNs, P2P, DNS."},
	{Axis: AxisDomain, Slug: "systems", Definition: "Operating systems, kernels, virtualization, low-level and embedded code."},
	{Axis: AxisDomain, Slug: "programming-languages", Definition: "Compilers, interpreters, runtimes, language tooling."},
	{Axis: AxisDomain, Slug: "observability", Definition: "Logging, metrics, tracing, monitoring."},
	{Axis: AxisDomain, Slug: "crypto", Definition: "Blockchains, wallets, smart contracts."},
	{Axis: AxisDomain, Slug: "graphics", Definition: "Rendering, design tools, fonts, visualization."},
	{Axis: AxisDomain, Slug: "media", Definition: "Audio, video and image processing."},
	{Axis: AxisDomain, Slug: "games", Definition: "Games and game engines."},
	{Axis: AxisDomain, Slug: "hardware", Definition: "Electronics, firmware, robotics, IoT."},
	{Axis: AxisDomain, Slug: "science", Definition: "Mathematics, physics, biology, research code."},
	{Axis: AxisDomain, Slug: "finance", Definition: "Trading, accounting, payments."},
	{Axis: AxisDomain, Slug: "productivity", Definition: "Notes, knowledge management, personal automation."},
	{Axis: AxisDomain, Slug: "other", Definition: "None of the domains fits."},
}

// IsSeed reports whether a slug belongs to the seed vocabulary.
func IsSeed(axis, slug string) bool {
	for _, e := range Seed {
		if e.Axis == axis && e.Slug == slug {
			return true
		}
	}
	return false
}

// seedVocab inserts missing seed slugs. When the table already had rows and a
// slug was added, vocab_version goes up by one.
func (db *DB) seedVocab(ctx context.Context) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var before int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM vocab`).Scan(&before); err != nil {
		return err
	}
	now := clock.Stamp(clock.Real{}.Now())
	inserted := int64(0)
	for _, e := range Seed {
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO vocab(axis, slug, definition, status, source, created_at)
			VALUES (?, ?, ?, 'active', 'seed', ?)`, e.Axis, e.Slug, e.Definition, now)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		inserted += n
	}
	if inserted == 0 {
		return nil
	}
	if before > 0 {
		if err := bumpVocabVersion(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func bumpVocabVersion(ctx context.Context, x execer) error {
	_, err := x.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES ('vocab_version', '1')
		ON CONFLICT(key) DO UPDATE SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT)`)
	return err
}

// Vocab returns the slugs of an axis with the given status ("" = any), in seed
// order for seed slugs and then by slug.
func (db *DB) Vocab(ctx context.Context, axis, status string) ([]VocabEntry, error) {
	rows, err := db.QueryContext(ctx, `SELECT axis, slug, definition, status, source FROM vocab
		WHERE (?1 = '' OR axis = ?1) AND (?2 = '' OR status = ?2)
		ORDER BY axis, CASE source WHEN 'seed' THEN 0 ELSE 1 END, created_at, slug`, axis, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VocabEntry
	for rows.Next() {
		var e VocabEntry
		if err := rows.Scan(&e.Axis, &e.Slug, &e.Definition, &e.Status, &e.Source); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Seed slugs keep the order of Seed, so prompts and facets read naturally.
	order := make(map[string]int, len(Seed))
	for i, e := range Seed {
		order[e.Axis+"/"+e.Slug] = i
	}
	rank := func(e VocabEntry) int {
		if i, ok := order[e.Axis+"/"+e.Slug]; ok {
			return i
		}
		return len(order)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Axis != out[j].Axis {
			return out[i].Axis < out[j].Axis
		}
		return rank(out[i]) < rank(out[j])
	})
	return out, nil
}

// IsActiveSlug reports whether slug is active on axis.
func (db *DB) IsActiveSlug(ctx context.Context, axis, slug string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM vocab WHERE axis = ? AND slug = ? AND status = 'active'`, axis, slug).Scan(&n)
	return n > 0, err
}

// VocabVersion returns meta.vocab_version.
func (db *DB) VocabVersion(ctx context.Context) (int, error) {
	return db.MetaInt(ctx, "vocab_version")
}

func itoa(n int) string { return strconv.Itoa(n) }
