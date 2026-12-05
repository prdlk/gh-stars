// Package benchgen writes a seeded synthetic database for benchmarks: README
// sizes are log-normal with a 13 KB median and words follow a Zipf distribution.
package benchgen

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/prdlk/gh-stars/internal/classify"
	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/store"
)

// Login is the account the generated database belongs to.
const Login = "bench"

var langs = []string{"Go", "Rust", "Python", "TypeScript", "JavaScript", "C", "C++", "Java", "Shell", "Ruby"}

// vocabulary of a few thousand pseudo-words; the first ones are the most frequent.
func vocabulary(r *rand.Rand, n int) []string {
	base := []string{"the", "and", "to", "of", "a", "in", "is", "for", "with", "you", "this", "on", "that", "it",
		"install", "run", "use", "data", "server", "client", "api", "build", "test", "config", "file", "command",
		"runtime", "library", "framework", "terminal", "model", "agent", "query", "database", "kubernetes", "docker"}
	out := append([]string{}, base...)
	const letters = "abcdefghijklmnopqrstuvwxyz"
	for len(out) < n {
		l := 3 + r.IntN(8)
		var b strings.Builder
		for range l {
			b.WriteByte(letters[r.IntN(len(letters))])
		}
		out = append(out, b.String())
	}
	return out
}

// Readme returns synthetic README text of about size bytes.
func readme(r *rand.Rand, z *rand.Zipf, words []string, size int) string {
	var b strings.Builder
	b.Grow(size + 64)
	b.WriteString("# Project\n\n")
	line := 0
	for b.Len() < size {
		b.WriteString(words[z.Uint64()])
		line++
		if line%14 == 0 {
			b.WriteByte('\n')
			if r.IntN(12) == 0 {
				b.WriteString("\n## Section\n\n")
			}
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// Generate writes an account database with n repositories under dir and points
// <dir>/github.com/current at it. It returns the account.
func Generate(ctx context.Context, dir string, n int, seed uint64) (paths.Account, error) {
	acct := paths.Account{Dir: dir, Host: "github.com", Login: Login}
	db, err := store.OpenRW(ctx, acct.DBPath())
	if err != nil {
		return acct, err
	}
	defer db.Close()
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	words := vocabulary(r, 20000)
	z := rand.NewZipf(r, 1.1, 2, uint64(len(words)-1))
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	run, _, err := db.StartRun(ctx, "manual", now)
	if err != nil {
		return acct, err
	}
	const page = 500
	for start := 0; start < n; start += page {
		var items []store.ListItem
		for i := start; i < min(start+page, n); i++ {
			topics := []string{words[20+r.IntN(400)], words[20+r.IntN(400)]}
			lang := langs[r.IntN(len(langs))]
			items = append(items, store.ListItem{
				NodeID: fmt.Sprintf("R_bench%06d", i), DatabaseID: int64(i), NameWithOwner: fmt.Sprintf("owner%d/repo%d", i%700, i),
				Owner: fmt.Sprintf("owner%d", i%700), Name: fmt.Sprintf("repo%d", i), URL: fmt.Sprintf("https://github.com/owner%d/repo%d", i%700, i),
				Description: new(strings.Join([]string{words[z.Uint64()], words[z.Uint64()], words[30+r.IntN(200)], words[z.Uint64()]}, " ")),
				StarredAt:   clock.Stamp(now.Add(-time.Duration(i) * time.Hour)), Stars: int(math.Exp(r.NormFloat64()*2 + 6)),
				Language: &lang, Topics: topics, PushedAt: new(clock.Stamp(now.Add(-time.Duration(r.IntN(900*24)) * time.Hour))),
			})
		}
		if _, err := db.ApplyListPage(ctx, run.ID, start/page+1, items, now); err != nil {
			return acct, err
		}
	}
	ids, err := idsByNode(ctx, db)
	if err != nil {
		return acct, err
	}
	for i := range n {
		size := int(13000 * math.Exp(r.NormFloat64()*0.9))
		size = min(max(size, 300), 200000)
		text := readme(r, z, words, size)
		rm := &store.ReadmeWrite{Status: "ok", Path: "README.md", SHA: fmt.Sprintf("%040d", i), Text: text,
			Excerpt: classify.Clean(text), ByteSize: int64(len(text))}
		if _, err := db.ApplyHydrate(ctx, ids[fmt.Sprintf("R_bench%06d", i)], store.DetailWrite{}, rm, now); err != nil {
			return acct, err
		}
	}
	if err := db.ListDone(ctx, now); err != nil {
		return acct, err
	}
	for k, v := range map[string]string{"host": acct.Host, "login": Login, "cleaner_version": fmt.Sprint(classify.CleanerVersion)} {
		if err := db.SetMeta(ctx, k, v); err != nil {
			return acct, err
		}
	}
	if err := db.FinishRun(ctx, run.ID, "ok", "done", "", "", now); err != nil {
		return acct, err
	}
	return acct, paths.WriteCurrent(dir, acct.Host, Login)
}

func idsByNode(ctx context.Context, db *store.DB) (map[string]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT node_id, id FROM repos`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var n string
		var id int64
		if err := rows.Scan(&n, &id); err != nil {
			return nil, err
		}
		out[n] = id
	}
	return out, rows.Err()
}
