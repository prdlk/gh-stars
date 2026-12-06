package cli

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/classify"
	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/ghapi"
	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/service"
	"github.com/prdlk/gh-stars/internal/store"
	"github.com/prdlk/gh-stars/internal/syncer"
)

var classifyModes = []string{"none", "regex", "auto", "claude", "codex", "opencode"}
var serviceActions = []string{"install", "start", "stop", "status", "uninstall"}

const minInterval = 30 * time.Minute

// progress writes phase progress to stderr: one updating line on a terminal,
// one line per finished phase otherwise.
type progress struct {
	s     *ioStreams
	phase string
	last  string
}

func (p *progress) update(phase string, done, total int) {
	line := fmt.Sprintf("%s %d", phase, done)
	if total >= 0 {
		line = fmt.Sprintf("%s %d/%d", phase, done, total)
	}
	if phase != p.phase {
		p.flush()
		p.phase = phase
	}
	p.last = line
	if p.s.errTTY {
		fmt.Fprintf(p.s.errOut, "\r\x1b[K%s", line)
	}
}

func (p *progress) line(l string) {
	if p.s.errTTY {
		fmt.Fprintf(p.s.errOut, "\r\x1b[K%s", l)
		p.last = ""
		return
	}
	p.last = l
}

func (p *progress) warn(msg string) {
	if p.s.errTTY {
		fmt.Fprintf(p.s.errOut, "\r\x1b[K")
	}
	fmt.Fprintf(p.s.errOut, "warning: %s\n", msg)
}

func (p *progress) flush() {
	if p.s.errTTY {
		fmt.Fprint(p.s.errOut, "\r\x1b[K")
	} else if p.last != "" {
		fmt.Fprintln(p.s.errOut, p.last)
	}
	p.last = ""
}

// askEngine asks once on stderr which engine to use, when stdin and stderr are terminals.
func askEngine(s *ioStreams) func([]string) (string, error) {
	if !s.inTTY || !s.errTTY {
		return nil
	}
	return func(engines []string) (string, error) {
		fmt.Fprintf(s.errOut, "Several LLM CLIs are on PATH: %s.\nWhich one should classify (saved as the default)? [%s] ",
			strings.Join(engines, ", "), engines[0])
		line, _ := bufio.NewReader(s.in).ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return engines[0], nil
		}
		for _, e := range engines {
			if e == line {
				return e, nil
			}
		}
		return "", apperr.New(apperr.Usage, "%q is not one of %s.", line, strings.Join(engines, ", "))
	}
}

func oneOf(v string, set []string) bool {
	for _, x := range set {
		if x == v {
			return true
		}
	}
	return false
}

func newSyncCmd(s *ioStreams) *cobra.Command {
	var (
		full, noReadme bool
		mode, model    string
		svcAction      string
		interval       time.Duration
		trigger        string
	)
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Copy your starred repositories and their READMEs into the local database",
		Long: `Sync the local database with your GitHub stars: the REST star list finds new and
removed stars, then GraphQL reads details and README text for repositories that
are new or were pushed since the last sync. The rule classifier runs afterwards.

--service installs a background service that runs this command every --time.`,
		Args: usageArgs(0),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if !oneOf(mode, classifyModes) {
				return apperr.New(apperr.Usage, "--classify %q: use one of %s.", mode, strings.Join(classifyModes, ", "))
			}
			dir, err := paths.DataDir()
			if err != nil {
				return err
			}
			host := paths.Host()
			if cmd.Flags().Changed("service") {
				return serviceCmd(ctx, s, svcAction, dir, host, interval, mode)
			}
			prog := &progress{s: s}
			var eng string
			switch mode {
			case "auto", "claude", "codex", "opencode":
				eng = mode
				if mode != "auto" {
					if _, err := classify.NewEngine(mode); err != nil || !classify.Available(mode) {
						return apperr.New(apperr.NoEngine, "%s is not on PATH.", mode).WithHint("Use --classify=regex")
					}
				} else if len(classify.EnginesOnPath()) == 0 {
					return apperr.New(apperr.NoEngine, "No LLM CLI (claude, codex, opencode) is on PATH.").WithHint("Use --classify=regex")
				}
			}
			client, err := ghapi.New(host, clock.Real{})
			if err != nil {
				return err
			}
			client.Warn = prog.warn
			opts := syncer.Options{Trigger: trigger, Full: full, NoReadme: noReadme, Progress: prog.update}
			if mode != "none" {
				opts.Classify = func(ctx context.Context, db *store.DB) (any, error) {
					acct := paths.Account{Dir: dir, Host: host}
					acct.Login, _ = db.Meta(ctx, "login")
					sum, err := classify.Run(ctx, db, acct.ClassifyLock(), classify.Options{
						Engine: eng, Model: model, Progress: prog.line, Ask: askEngine(s),
					})
					out := obj{{"mode", mode}}
					if sum != nil {
						n := sum.Regex.Classified
						failed := 0
						if sum.LLM != nil {
							n += sum.LLM.Classified
							failed = sum.LLM.Failed
						}
						out = append(out, kv{"classified", n}, kv{"unclassified", sum.Unclassified}, kv{"failed", failed})
					}
					if apperr.Is(err, apperr.Busy) {
						prog.warn("another classify run holds the lock; classification skipped")
						return out, nil
					}
					return out, err
				}
			}
			sum, err := syncer.Run(ctx, dir, host, client, opts)
			prog.flush()
			if sum != nil {
				if s.jsonOut {
					if jerr := s.emitJSON(sum); jerr != nil {
						return jerr
					}
				} else {
					fmt.Fprintln(s.out, syncLine(sum))
				}
			}
			return err
		}),
	}
	fl := cmd.Flags()
	fl.BoolVar(&full, "full", false, "Hydrate every repository and refetch every README")
	fl.BoolVar(&noReadme, "no-readme", false, "Read details only, no README text")
	fl.StringVar(&mode, "classify", "regex", "Classify after sync: "+strings.Join(classifyModes, ", ")+"; bare --classify means auto")
	fl.Lookup("classify").NoOptDefVal = "auto"
	fl.StringVar(&model, "model", "", "Model for --classify with an engine")
	fl.StringVar(&svcAction, "service", "", "Background service: "+strings.Join(serviceActions, ", ")+"; bare --service means install")
	fl.Lookup("service").NoOptDefVal = "install"
	fl.DurationVar(&interval, "time", 12*time.Hour, "Service interval (minimum 30m)")
	fl.StringVar(&trigger, "trigger", "manual", "")
	_ = fl.MarkHidden("trigger")
	return cmd
}

func syncLine(sum *syncer.Summary) string {
	d := time.Duration(sum.DurationMS) * time.Millisecond
	dur := fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	if d < time.Minute {
		dur = fmt.Sprintf("%.1fs", d.Seconds())
	}
	classified := ""
	if m, ok := sum.Classify.(obj); ok {
		for _, f := range m {
			if f.K == "classified" {
				classified = fmt.Sprintf(", %d classified", f.V)
			}
		}
	}
	line := fmt.Sprintf("Synced %s: %d new, %d removed, %d refreshed, %s changed%s (%s).",
		plural(sum.Stars.Total, "star", "stars"), sum.Stars.Added, sum.Stars.Unstarred, sum.Hydrate.Hydrated,
		plural(sum.Readmes.Changed, "README", "READMEs"), classified, dur)
	if sum.Status != "ok" {
		line += " Status: " + sum.Status + "."
	}
	return line
}

func serviceCmd(ctx context.Context, s *ioStreams, action, dir, host string, interval time.Duration, mode string) error {
	var info *service.Info
	var err error
	switch action {
	case "install":
		if interval < minInterval {
			return apperr.New(apperr.Usage, "--time %s: the minimum is 30m.", interval)
		}
		prog := &progress{s: s}
		info, err = service.Install(service.InstallOptions{Dir: dir, Host: host, Interval: interval, Classify: mode, Warn: prog.warn})
	case "start":
		info, err = service.Start(dir)
	case "stop":
		info, err = service.Stop(dir)
	case "status":
		info = service.Describe(dir)
	case "uninstall":
		info, err = service.Uninstall(dir)
	case "run":
		return service.RunScheduler(ctx, dir, interval, mode)
	default:
		return apperr.New(apperr.Usage, "--service %q: use one of %s.", action, strings.Join(serviceActions, ", "))
	}
	if err != nil {
		return err
	}
	if s.jsonOut {
		return s.emitJSON(obj{{"schema_version", schemaVersion}, {"service", info}})
	}
	printServiceLine(s, info)
	if info.LogPath != "" {
		fmt.Fprintf(s.out, "Log: %s\n", info.LogPath)
	}
	return nil
}
