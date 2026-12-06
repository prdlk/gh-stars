package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/classify"
	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/service"
	"github.com/prdlk/gh-stars/internal/store"
)

func newStatusCmd(s *ioStreams) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the local database, the last sync, classification and the service",
		Long: `Show whether a local database exists, how fresh it is, how much of it is
classified and whether the background service runs. It never fails because
nothing is synced: it reports "synced": false and exits 0.`,
		Args: usageArgs(0),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			acct, ok, err := paths.Resolve()
			if err != nil {
				return err
			}
			svc := service.Describe(acct.Dir)
			o := obj{{"schema_version", schemaVersion}}
			if !ok || !store.Exists(acct.DBPath()) {
				var login any
				if acct.Login != "" {
					login = acct.Login
				}
				o = append(o, kv{"synced", false}, kv{"host", acct.Host}, kv{"login", login}, kv{"db_path", nil},
					kv{"service", svc})
				if s.jsonOut {
					return s.emitJSON(o)
				}
				fmt.Fprintf(s.out, "Not synced on %s. Run: gh stars sync\n", acct.Host)
				printServiceLine(s, svc)
				return nil
			}
			db, err := store.OpenRO(ctx, acct.DBPath())
			if err != nil {
				return err
			}
			defer db.Close()
			synced, err := db.Synced(ctx)
			if err != nil {
				return err
			}
			counts, cc, err := db.StatusCounts(ctx)
			if err != nil {
				return err
			}
			schema, _ := db.MetaInt(ctx, "schema_version")
			vocab, _ := db.VocabVersion(ctx)
			engine, _ := db.Meta(ctx, "default_engine")
			login, _ := db.Meta(ctx, "login")
			if login == "" {
				login = acct.Login
			}
			last, err := db.LastRun(ctx)
			if err != nil {
				return err
			}
			var lastSync any
			if last != nil {
				lastSync = obj{{"run_id", last.ID}, {"trigger", last.Trigger}, {"status", last.Status},
					{"phase", last.Phase}, {"started_at", last.StartedAt}, {"finished_at", nilIfEmpty(last.FinishedAt)},
					{"added", last.Added}, {"unstarred", last.Unstarred}, {"error_code", nilIfEmpty(last.ErrorCode)}}
			}
			var defEngine any
			if engine != "" {
				defEngine = engine
			}
			class := obj{{"classified", cc.Classified}, {"unclassified", cc.Unclassified}, {"stale", cc.Stale},
				{"by_method", obj{{"regex", cc.ByMethod["regex"]}, {"llm", cc.ByMethod["llm"]}}},
				{"vocab_version", vocab}, {"default_engine", defEngine}, {"engines_on_path", classify.EnginesOnPath()}}
			o = append(o, kv{"synced", synced}, kv{"host", acct.Host}, kv{"login", login}, kv{"db_path", acct.DBPath()},
				kv{"db_schema_version", schema}, kv{"db_size_bytes", db.SizeBytes()}, kv{"counts", counts},
				kv{"classification", class}, kv{"last_sync", lastSync}, kv{"service", svc})
			if s.jsonOut {
				return s.emitJSON(o)
			}
			fmt.Fprintf(s.out, "%s@%s: %d starred, %d removed (%s)\n", login, acct.Host, counts.Starred, counts.Unstarred, acct.DBPath())
			fmt.Fprintf(s.out, "READMEs: %d stored, %d missing; %d waiting for details\n", counts.ReadmeOK, counts.ReadmeMissing, counts.NeedsHydrate)
			fmt.Fprintf(s.out, "Classified: %d (%d by rules, %d by LLM), %d unclassified, %d stale\n",
				cc.Classified, cc.ByMethod["regex"], cc.ByMethod["llm"], cc.Unclassified, cc.Stale)
			if last != nil {
				fmt.Fprintf(s.out, "Last sync: %s at %s (%s)\n", last.Status, last.StartedAt, last.Trigger)
			}
			printServiceLine(s, svc)
			return nil
		}),
	}
}

func printServiceLine(s *ioStreams, svc *service.Info) {
	line := "Service: " + svc.State
	if svc.Interval != "" {
		line += ", every " + svc.Interval
	}
	if svc.NextRunAt != nil {
		line += ", next run " + *svc.NextRunAt
	}
	fmt.Fprintln(s.out, line)
}

func newFacetsCmd(s *ioStreams) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "facets [category|domain|language|topic|license|activity|owner]...",
		Short: "Show the values the filters accept, with counts",
		Long: `Count the values of each filter axis over starred repositories. Category and
domain list every active slug with its definition, including slugs with no
repository. With no axis, all axes are shown.`,
		RunE: run(func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			axes := args
			if len(axes) == 0 {
				axes = store.Facets
			}
			for _, a := range axes {
				valid := false
				for _, f := range store.Facets {
					valid = valid || a == f
				}
				if !valid {
					return apperr.New(apperr.Usage, "Unknown facet %q.", a).WithHint("Facets: " + strings.Join(store.Facets, ", "))
				}
			}
			if limit < 0 {
				return apperr.New(apperr.Usage, "--limit must not be negative.")
			}
			db, _, err := openRead(ctx)
			if err != nil {
				return err
			}
			defer db.Close()
			facets := obj{}
			for _, a := range axes {
				vals, err := db.Facet(ctx, a, limit)
				if err != nil {
					return err
				}
				facets = append(facets, kv{a, vals})
			}
			if s.jsonOut {
				return s.emitJSON(obj{{"schema_version", schemaVersion}, {"facets", facets}})
			}
			for i, f := range facets {
				if i > 0 {
					fmt.Fprintln(s.out)
				}
				fmt.Fprintln(s.out, strings.ToUpper(f.K))
				for _, v := range f.V.([]store.FacetValue) {
					name := "(none)"
					if v.Value != nil {
						name = *v.Value
					}
					line := fmt.Sprintf("%-24s %6d", name, v.Count)
					if v.Definition != nil {
						line += "  " + *v.Definition
					}
					fmt.Fprintln(s.out, line)
				}
			}
			return nil
		}),
	}
	cmd.Flags().IntVar(&limit, "limit", 30, "Values per axis; 0 means no limit")
	return cmd
}
