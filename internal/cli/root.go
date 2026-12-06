// Package cli defines the gh stars commands and their output.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/store"
)

// Execute runs the command line and returns the exit status.
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return execute(ctx, newIO(), os.Args[1:])
}

func execute(ctx context.Context, s *ioStreams, args []string) int {
	root := newRoot(s)
	root.SetArgs(args)
	root.SetOut(s.out)
	root.SetErr(s.errOut)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	var e *apperr.Error
	if !errors.As(err, &e) {
		if ctx.Err() != nil {
			e = apperr.As(ctx.Err())
		} else {
			// Only cobra returns untyped errors: unknown commands, flags and arguments.
			e = apperr.New(apperr.Usage, "%s", err.Error()).WithHint("Run: gh stars --help")
		}
	}
	printError(s.errOut, e, jsonRequested(args))
	return apperr.Exit(e.Code)
}

func jsonRequested(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--json" || strings.HasPrefix(a, "--json=") || a == "--jq" || strings.HasPrefix(a, "--jq=") {
			return true
		}
	}
	return false
}

// run wraps a command body so every error it returns is typed.
func run(fn func(cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if err := fn(cmd, args); err != nil {
			return apperr.As(err)
		}
		return nil
	}
}

func usageArgs(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) > n {
			return apperr.New(apperr.Usage, "%s takes at most %d argument(s), got %d.", cmd.CommandPath(), n, len(args)).
				WithHint("Run: " + cmd.CommandPath() + " --help")
		}
		return nil
	}
}

func newRoot(s *ioStreams) *cobra.Command {
	var jsonFlag bool
	root := &cobra.Command{
		Use:   "stars",
		Short: "Search your GitHub stars from a local database",
		Long: `gh stars keeps a local SQLite copy of your starred repositories, with their
README text, and answers list, query and fetch from it without the network.

Start with: gh stars sync`,
		Annotations:   map[string]string{cobra.CommandDisplayNameAnnotation: "gh stars"},
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			s.jsonOut = jsonFlag || s.jqExpr != ""
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetHelpCommand(&cobra.Command{Hidden: true})
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return apperr.New(apperr.Usage, "%s", err.Error()).WithHint("Run: " + cmd.CommandPath() + " --help")
	})
	root.PersistentFlags().BoolVar(&jsonFlag, "json", false, "Output JSON")
	root.PersistentFlags().StringVar(&s.jqExpr, "jq", "", "Filter JSON output with a jq `expression` (implies --json)")
	root.AddCommand(newSyncCmd(s), newListCmd(s), newQueryCmd(s), newFetchCmd(s), newClassifyCmd(s),
		newStatusCmd(s), newFacetsCmd(s), newSkillCmd(s))
	return root
}

// openRead opens the current account's database read-only and requires a completed sync.
func openRead(ctx context.Context) (*store.DB, paths.Account, error) {
	acct, ok, err := paths.Resolve()
	if err != nil {
		return nil, acct, err
	}
	if !ok {
		return nil, acct, apperr.New(apperr.NotSynced, "No local database for %s.", acct.Host).WithHint("Run: gh stars sync")
	}
	if !store.Exists(acct.DBPath()) {
		return nil, acct, apperr.New(apperr.NotSynced, "No local database for %s@%s.", acct.Login, acct.Host).WithHint("Run: gh stars sync")
	}
	db, err := store.OpenRO(ctx, acct.DBPath())
	if err != nil {
		return nil, acct, err
	}
	if err := db.RequireSynced(ctx); err != nil {
		db.Close()
		return nil, acct, err
	}
	return db, acct, nil
}

// openWrite opens the current account's database for writing; it must exist.
func openWrite(ctx context.Context) (*store.DB, paths.Account, error) {
	acct, ok, err := paths.Resolve()
	if err != nil {
		return nil, acct, err
	}
	if !ok || !store.Exists(acct.DBPath()) {
		return nil, acct, apperr.New(apperr.NotSynced, "No local database for %s.", acct.Host).WithHint("Run: gh stars sync")
	}
	db, err := store.OpenRW(ctx, acct.DBPath())
	if err != nil {
		return nil, acct, err
	}
	if err := db.RequireSynced(ctx); err != nil {
		db.Close()
		return nil, acct, err
	}
	return db, acct, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
