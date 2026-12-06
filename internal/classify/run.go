// Package classify assigns categories and domains: the README cleaner, the rule
// step, the LLM step and the vocabulary life cycle (PLAN.md section 6).
package classify

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/store"
)

// Options control a classify run.
type Options struct {
	// Engine is "" for the rule step only, "auto" for the default engine, or an engine name.
	Engine string
	All    bool
	Limit  int
	Model  string
	Jobs   int
	// Progress receives status lines; may be nil.
	Progress func(line string)
	// Ask chooses among several engines; nil when the session is not interactive.
	Ask   func(engines []string) (string, error)
	Clock clock.Clock
}

// LLMSummary reports the LLM step.
type LLMSummary struct {
	Engine     string `json:"engine"`
	Model      string `json:"model"`
	Batches    int    `json:"batches"`
	Classified int    `json:"classified"`
	Failed     int    `json:"failed"`
}

// Summary reports a classify run (PLAN.md section 7).
type Summary struct {
	SchemaVersion int `json:"schema_version"`
	Scope         int `json:"scope"`
	Regex         struct {
		Classified int `json:"classified"`
	} `json:"regex"`
	LLM          *LLMSummary `json:"llm"`
	Unclassified int         `json:"unclassified"`
	VocabVersion int         `json:"vocab_version"`
}

// Available reports whether an engine's CLI is on PATH.
func Available(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// ResolveEngine picks the engine: the flag; else meta.default_engine when on
// PATH; else the one engine on PATH; else ask, or take the first.
func ResolveEngine(ctx context.Context, db *store.DB, flag string, ask func([]string) (string, error)) (Engine, error) {
	if flag != "" && flag != "auto" {
		if _, err := NewEngine(flag); err != nil {
			return nil, apperr.New(apperr.Usage, "Unknown engine %q.", flag)
		}
		if !Available(flag) {
			return nil, apperr.New(apperr.NoEngine, "%s is not on PATH.", flag).WithHint("Install it, or run: gh stars classify --regex")
		}
		return NewEngine(flag)
	}
	if def, _ := db.Meta(ctx, "default_engine"); def != "" && Available(def) {
		return NewEngine(def)
	}
	on := EnginesOnPath()
	switch {
	case len(on) == 0:
		return nil, apperr.New(apperr.NoEngine, "No LLM CLI (claude, codex, opencode) is on PATH.").WithHint("Run: gh stars classify --regex")
	case len(on) == 1 || ask == nil:
		return NewEngine(on[0])
	}
	choice, err := ask(on)
	if err != nil {
		return nil, err
	}
	e, err := NewEngine(choice)
	if err != nil {
		return nil, apperr.New(apperr.Usage, "Unknown engine %q.", choice)
	}
	if !db.ReadOnly {
		if err := db.SetMeta(ctx, "default_engine", choice); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// Run classifies the repositories in scope: the rule step, then the engine for
// what the rules left. It holds the classify lock at lockPath.
func Run(ctx context.Context, db *store.DB, lockPath string, o Options) (*Summary, error) {
	unlock, err := store.TryLock(lockPath, "classify run")
	if err != nil {
		return nil, err
	}
	defer unlock()
	clk := o.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	var eng Engine
	if o.Engine != "" {
		if eng, err = ResolveEngine(ctx, db, o.Engine, o.Ask); err != nil {
			return nil, err
		}
	}
	if err := RefreshExcerpts(ctx, db); err != nil {
		return nil, err
	}
	rs, err := LoadRules()
	if err != nil {
		return nil, err
	}
	vv, err := db.VocabVersion(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := db.ClassifyScope(ctx, store.ScopeOptions{All: o.All, WithNullPrimary: eng != nil, Limit: o.Limit})
	if err != nil {
		return nil, err
	}
	sum := &Summary{SchemaVersion: 1, Scope: len(scope), VocabVersion: vv}

	// Rule step.
	labels := rs.ScoreAll(scope)
	final := make(map[int64]store.Labels, len(scope))
	var writes []store.ClassWrite
	regexOnlyAll := eng == nil && o.All
	for i := range scope {
		in := &scope[i]
		cur := store.Labels{Category: deref(in.PrimaryCategory), Domain: deref(in.PrimaryDomain)}
		final[in.ID] = cur
		wasLLM := in.Method != nil && *in.Method == "llm"
		if wasLLM && !regexOnlyAll {
			continue
		}
		l := labels[i]
		if l.Empty() {
			if in.Method != nil && *in.Method == "regex" {
				writes = append(writes, store.ClassWrite{RepoID: in.ID, Clear: true})
				final[in.ID] = store.Labels{}
			}
			continue
		}
		writes = append(writes, store.ClassWrite{RepoID: in.ID, Labels: l, Method: "regex",
			RulesVersion: rs.Version, VocabVersion: vv, ReadmeSHA: in.ReadmeSHA})
		final[in.ID] = l
		sum.Regex.Classified++
	}
	if err := db.WriteClassifications(ctx, writes, clk.Now()); err != nil {
		return nil, err
	}
	if err := db.SetMeta(ctx, "rules_version", strconv.Itoa(rs.Version)); err != nil {
		return nil, err
	}
	if o.Progress != nil {
		o.Progress(fmt.Sprintf("rules %d/%d", len(scope), len(scope)))
	}

	// LLM step.
	if eng != nil {
		var todo []*store.ClassifyInput
		for i := range scope {
			in := &scope[i]
			l := final[in.ID]
			wasLLM := in.Method != nil && *in.Method == "llm"
			if o.All || wasLLM || l.Category == "" || l.Domain == "" {
				todo = append(todo, in)
			}
		}
		llm, err := runLLM(ctx, db, eng, todo, vv, o, clk, final)
		sum.LLM = llm
		if err != nil {
			sum.Unclassified = countUnclassified(final)
			return sum, err
		}
	}
	sum.Unclassified = countUnclassified(final)
	return sum, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// countUnclassified counts repositories with no primary slug on either axis,
// the same rule status uses (a classification row exists once one axis is set).
func countUnclassified(final map[int64]store.Labels) int {
	n := 0
	for _, l := range final {
		if l.Empty() {
			n++
		}
	}
	return n
}

type batchResult struct {
	batch  Batch
	labels map[int64]store.Labels
	model  string
	err    error
}

func activeSet(v []store.VocabEntry) map[string]bool {
	m := make(map[string]bool, len(v))
	for _, e := range v {
		m[e.Slug] = true
	}
	return m
}

func runLLM(ctx context.Context, db *store.DB, eng Engine, todo []*store.ClassifyInput, vv int, o Options,
	clk clock.Clock, final map[int64]store.Labels) (*LLMSummary, error) {
	sum := &LLMSummary{Engine: eng.Name(), Model: usedModel(o.Model)}
	if len(todo) == 0 {
		return sum, nil
	}
	cats, err := db.Vocab(ctx, store.AxisCategory, "active")
	if err != nil {
		return sum, err
	}
	doms, err := db.Vocab(ctx, store.AxisDomain, "active")
	if err != nil {
		return sum, err
	}
	catSet, domSet := activeSet(cats), activeSet(doms)
	batches := Batches(todo)
	sum.Batches = len(batches)
	jobs := o.Jobs
	if jobs < 1 {
		jobs = 4
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	in := make(chan Batch)
	out := make(chan batchResult)
	for range min(jobs, len(batches)) {
		go func() {
			for b := range in {
				ids := make(map[int64]bool, len(b.Inputs))
				for _, x := range b.Inputs {
					ids[x.ID] = true
				}
				text, model, err := eng.Run(ctx, Prompt(cats, doms, b.Blocks), o.Model)
				r := batchResult{batch: b, model: model, err: err}
				if err == nil {
					r.labels = Validate(ExtractArray(text), ids, catSet, domSet)
				}
				select {
				case out <- r:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		defer close(in)
		for _, b := range batches {
			select {
			case in <- b:
			case <-ctx.Done():
				return
			}
		}
	}()

	streak := 0
	var lastErr error
	for done := range len(batches) {
		var r batchResult
		select {
		case r = <-out:
		case <-ctx.Done():
			return sum, ctx.Err()
		}
		if r.err != nil || len(r.labels) == 0 {
			sum.Failed += len(r.batch.Inputs)
			streak++
			lastErr = r.err
			if lastErr == nil {
				lastErr = &EngineError{Engine: eng.Name(), Msg: "the answer had no valid row"}
			}
		} else {
			streak = 0
			sum.Failed += len(r.batch.Inputs) - len(r.labels)
			var writes []store.ClassWrite
			for _, x := range r.batch.Inputs {
				l, ok := r.labels[x.ID]
				if !ok {
					continue
				}
				writes = append(writes, store.ClassWrite{RepoID: x.ID, Labels: l, Method: "llm", Engine: eng.Name(),
					Model: usedModel(o.Model), PromptVersion: PromptVersion, VocabVersion: vv, ReadmeSHA: x.ReadmeSHA})
				final[x.ID] = l
			}
			if err := db.WriteClassifications(context.WithoutCancel(ctx), writes, clk.Now()); err != nil {
				return sum, err
			}
			sum.Classified += len(writes)
		}
		if o.Progress != nil {
			o.Progress(fmt.Sprintf("llm batch %d/%d, %d failed", done+1, len(batches), sum.Failed))
		}
		if streak >= 3 {
			cancel()
			e := apperr.New(apperr.EngineFailed, "%s failed three times in a row: %v", eng.Name(), lastErr).
				WithHint("Check that the CLI is logged in, or run: gh stars classify --regex")
			var ee *EngineError
			if errors.As(lastErr, &ee) {
				e.Detail = ee.Detail
			}
			return sum, e
		}
	}
	return sum, nil
}
