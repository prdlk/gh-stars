# gh-stars

A [GitHub CLI](https://cli.github.com/) extension that keeps a local SQLite copy of the repositories you starred, with their README text, and answers `list`, `query` and `fetch` from it in milliseconds, without the network. Every read command has JSON output for coding agents.

Authentication comes from `gh` (`gh auth login`, `GH_TOKEN`, `GITHUB_TOKEN`); `GH_HOST` selects a GitHub Enterprise host.

## Install

```sh
gh extension install prdlk/gh-stars
gh stars sync          # first sync: minutes for a few thousand stars
```

Precompiled binaries for 12 platforms are attached to each [release](https://github.com/prdlk/gh-stars/releases).

### Name conflict

Other extensions are also called `gh-stars`. `gh` installs only one extension per name; if the install fails with "there is already an installed extension that provides the "stars" command", remove the other one first:

```sh
gh extension remove stars
gh extension install prdlk/gh-stars
```

## Commands

| Command | What it does |
| --- | --- |
| `gh stars sync` | Copy stars, details and READMEs into the local database; classify with rules |
| `gh stars list` | Browse stars (interactive table on a terminal, TSV when piped) |
| `gh stars query <text>` | Ranked full-text search over name, description, topics and README |
| `gh stars fetch <owner/repo>` | Every field and the README of one repository |
| `gh stars classify` | Assign categories and domains with rules and an LLM CLI |
| `gh stars status` | Database, last sync, classification and service state |
| `gh stars facets` | Values the filters accept, with counts |
| `gh stars skill install` | Install the agent skill for Claude Code, Codex and opencode |

Run `gh stars <command> --help` for every flag.

### Searching

```sh
gh stars query 'wasm runtime'                         # ranked by bm25
gh stars query '"vector database" OR embeddings'      # FTS5: phrases, AND, OR, NOT, prefix*
gh stars query 'topics:mcp' --lang go                  # column filters: name, description, topics, readme
gh stars query --domain ai-agents --activity active    # filters only
gh stars list --sort stars --limit 20
gh stars fetch charmbracelet/bubbletea
```

Filters, shared by `list` and `query`: `--owner`, `--lang`, `--topic` (repeatable), `--category`, `--domain`, `--license`, `--activity` (`active`, `maintained`, `slow`, `dormant`, `archived`, `unknown`), `--starred-after`, `--starred-before`, `--pushed-after`, `--min-stars`, `--include-unstarred`.

Text that is not valid FTS5 (`owner/name`, `node.js`, `c++`) runs again as quoted terms; JSON output reports `"query_mode": "literal"`.

### Output for scripts and agents

- `--json` prints one JSON document with `schema_version`; `--jq <expr>` filters it.
- `--fields a,b,c` (or `all`) picks fields for `list` and `query`.
- `list --csv` prints CSV with a header row.
- Errors exit non-zero and, with `--json`, print `{"schema_version":1,"error":{"code","message","hint"}}` on stderr.

| Exit | Error codes |
| --- | --- |
| 2 | `usage`, `bad_query` |
| 3 | `not_synced` |
| 4 | `auth` |
| 5 | `rate_limited` |
| 6 | `no_engine`, `engine_failed` |
| 7 | `not_found` |
| 8 | `busy` |
| 9 | `network`, `api` |
| 10 | `service`, `unsupported` |
| 130 | interrupted |

`gh stars skill install` writes a `SKILL.md` that teaches Claude Code, Codex and opencode to use these commands.

## Classification

Each repository gets a category (what kind of repository: `library`, `cli-tool`, `awesome-list`, …) and a domain (what it is about: `ai-agents`, `databases`, `devops`, …) from a controlled vocabulary; `gh stars facets category domain` lists them with definitions.

- `sync` runs the offline rule step after every sync.
- `gh stars classify` runs the rules, then an LLM CLI for what the rules left: `claude` (2.1.259 or later), `codex` or `opencode`. The prompt goes on stdin; the engines run without tools in an empty directory, and only vocabulary slugs from their answers are stored.
- `--regex` runs the rules only; `--all` reclassifies everything; `--discover`, `--accept` and `--retire` change the vocabulary.

## Background sync

```sh
gh stars sync --service --time=12h     # install and start a user service
gh stars sync --service=status
gh stars sync --service=uninstall
```

Linux uses a systemd user unit, macOS a launchd agent, Windows a per-user Task Scheduler task. The service never stores a token: it needs `gh` to be logged in with its own credential store, not only `GH_TOKEN` in a shell. On Linux the service runs only while you are logged in unless lingering is enabled (`loginctl enable-linger $USER`). `--classify=<engine>` at install lets the service run an LLM after each sync; by default it runs only the rule step.

## Data

One database per host and account: `$XDG_DATA_HOME/gh-stars/<host>/<login>/stars.db` (default `~/.local/share/gh-stars`, `%LocalAppData%\gh-stars` on Windows). `GH_STARS_DIR` moves it; `GH_STARS_LOGIN` picks an account when you sync several. Deleting the directory removes everything.

## Build from source

Requires Go 1.27.

```sh
go build -o gh-stars .
gh extension install .
go test ./...
go test -tags bench -run TestReadLatency -v ./bench/   # latency on a synthetic 5,000-repository database
```
