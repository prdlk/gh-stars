package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/classify"
	"github.com/prdlk/gh-stars/internal/store"
)

func newClassifyCmd(s *ioStreams) *cobra.Command {
	var (
		regex, claude, codex, opencode bool
		all                            bool
		limit, jobs                    int
		model                          string
		discover                       bool
		accept, retire                 string
	)
	cmd := &cobra.Command{
		Use:   "classify",
		Short: "Assign categories and domains with rules and an LLM CLI",
		Long: `Classify starred repositories on two axes, category and domain, from a
controlled vocabulary (see gh stars facets category domain). The rule step runs
offline; an LLM CLI (claude, codex or opencode) takes what the rules left.

Without an engine flag the default engine is used; --regex runs the rules only.
Scope: repositories never classified, or whose README changed. --all takes every
starred repository.

Vocabulary: --discover asks the engine for new slugs and stores them as
proposed; --accept activates them; --retire removes slugs that are not seed slugs.`,
		Args: usageArgs(0),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			engine := "auto"
			n := 0
			for name, on := range map[string]bool{"": regex, "claude": claude, "codex": codex, "opencode": opencode} {
				if on {
					n++
					engine = name
				}
			}
			if n > 1 {
				return apperr.New(apperr.Usage, "--regex, --claude, --codex and --opencode cannot be combined.")
			}
			if jobs < 1 || jobs > 8 {
				return apperr.New(apperr.Usage, "--jobs must be between 1 and 8.")
			}
			if limit < 0 {
				return apperr.New(apperr.Usage, "--limit must not be negative.")
			}
			db, acct, err := openWrite(ctx)
			if err != nil {
				return err
			}
			defer db.Close()
			prog := &progress{s: s}

			switch {
			case accept != "":
				done, err := db.AcceptSlugs(ctx, splitList(accept))
				if err != nil {
					return err
				}
				return vocabResult(ctx, s, db, "accepted", done)
			case retire != "":
				var slugs []string
				for _, sl := range splitList(retire) {
					axis, slug, _ := strings.Cut(sl, "/")
					if slug == "" {
						slug = axis
					}
					if store.IsSeed(store.AxisCategory, slug) || store.IsSeed(store.AxisDomain, slug) {
						return apperr.New(apperr.Usage, "%q is a seed slug and cannot be retired.", slug)
					}
					slugs = append(slugs, sl)
				}
				done, err := db.RetireSlugs(ctx, slugs)
				if err != nil {
					return err
				}
				return vocabResult(ctx, s, db, "retired", done)
			case discover:
				if engine == "" {
					return apperr.New(apperr.Usage, "--discover needs an engine, not --regex.")
				}
				eng, err := classify.ResolveEngine(ctx, db, engine, askEngine(s))
				if err != nil {
					return err
				}
				prog.line("discover: asking " + eng.Name())
				props, err := classify.Discover(ctx, db, eng, model, time.Now())
				prog.flush()
				if err != nil {
					return err
				}
				if s.jsonOut {
					if props == nil {
						props = []classify.Proposal{}
					}
					return s.emitJSON(obj{{"schema_version", schemaVersion}, {"proposed", props}})
				}
				if len(props) == 0 {
					fmt.Fprintln(s.out, "No new slugs proposed.")
					return nil
				}
				for _, p := range props {
					fmt.Fprintf(s.out, "%s/%s: %s\n", p.Axis, p.Slug, p.Definition)
				}
				fmt.Fprintln(s.out, "\nActivate with: gh stars classify --accept=<slug,...|all>")
				return nil
			}

			sum, err := classify.Run(ctx, db, acct.ClassifyLock(), classify.Options{
				Engine: engine, All: all, Limit: limit, Model: model, Jobs: jobs, Progress: prog.line, Ask: askEngine(s),
			})
			prog.flush()
			if sum != nil {
				if s.jsonOut {
					if jerr := s.emitJSON(sum); jerr != nil {
						return jerr
					}
				} else {
					fmt.Fprintln(s.out, classifyLine(sum))
				}
			}
			return err
		}),
	}
	fl := cmd.Flags()
	fl.BoolVar(&regex, "regex", false, "Rule step only; no LLM, no network")
	fl.BoolVar(&claude, "claude", false, "Rules, then claude")
	fl.BoolVar(&codex, "codex", false, "Rules, then codex")
	fl.BoolVar(&opencode, "opencode", false, "Rules, then opencode")
	fl.BoolVar(&all, "all", false, "Classify every starred repository")
	fl.IntVar(&limit, "limit", 0, "At most `n` repositories")
	fl.StringVar(&model, "model", "", "Model for the engine")
	fl.IntVar(&jobs, "jobs", 4, "Parallel engine calls (1-8)")
	fl.BoolVar(&discover, "discover", false, "Propose new vocabulary slugs")
	fl.StringVar(&accept, "accept", "", "Activate proposed `slugs` (comma-separated, or all)")
	fl.StringVar(&retire, "retire", "", "Retire `slugs` (comma-separated)")
	return cmd
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func vocabResult(ctx context.Context, s *ioStreams, db *store.DB, verb string, slugs []string) error {
	vv, err := db.VocabVersion(ctx)
	if err != nil {
		return err
	}
	if slugs == nil {
		slugs = []string{}
	}
	if s.jsonOut {
		return s.emitJSON(obj{{"schema_version", schemaVersion}, {verb, slugs}, {"vocab_version", vv}})
	}
	if len(slugs) == 0 {
		fmt.Fprintf(s.out, "Nothing %s.\n", verb)
		return nil
	}
	fmt.Fprintf(s.out, "%s %s; vocabulary version %d.\n", strings.ToUpper(verb[:1])+verb[1:], strings.Join(slugs, ", "), vv)
	return nil
}

func classifyLine(sum *classify.Summary) string {
	n := sum.Regex.Classified
	llm, failed := "", 0
	if sum.LLM != nil {
		n += sum.LLM.Classified
		failed = sum.LLM.Failed
		llm = fmt.Sprintf(", %d by %s", sum.LLM.Classified, sum.LLM.Engine)
	}
	return fmt.Sprintf("Classified %d of %d: %d by rules%s; %d unclassified, %d failed.",
		n, sum.Scope, sum.Regex.Classified, llm, sum.Unclassified, failed)
}
