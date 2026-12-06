package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cli/go-gh/v2/pkg/jq"
	"github.com/cli/go-gh/v2/pkg/term"

	"github.com/prdlk/gh-stars/internal/apperr"
)

// schemaVersion is the version of every JSON document (PLAN.md section 10).
const schemaVersion = 1

// io bundles the streams and the output mode of one invocation.
type ioStreams struct {
	in       io.Reader
	out      io.Writer
	errOut   io.Writer
	outTTY   bool
	inTTY    bool
	errTTY   bool
	color    bool
	jsonOut  bool
	jqExpr   string
	termSize func() (int, int, error)
}

func newIO() *ioStreams {
	t := term.FromEnv()
	return &ioStreams{
		in: os.Stdin, out: t.Out(), errOut: t.ErrOut(),
		outTTY: t.IsTerminalOutput(), inTTY: term.IsTerminal(os.Stdin), errTTY: term.IsTerminal(os.Stderr),
		color: t.IsColorEnabled(), termSize: t.Size,
	}
}

// tui reports whether a TUI may open: stdin and stdout are terminals and no machine output was asked for.
func (s *ioStreams) tui() bool { return s.inTTY && s.outTTY && !s.jsonOut }

// kv is one member of an ordered JSON object.
type kv struct {
	K string
	V any
}

// obj is a JSON object that keeps its member order.
type obj []kv

func (o obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(m.K)
		b.Write(k)
		b.WriteByte(':')
		v, err := marshal(m.V)
		if err != nil {
			return nil, err
		}
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// emitJSON writes v to stdout as one JSON document, or the result of --jq.
func (s *ioStreams) emitJSON(v any) error {
	b, err := marshal(v)
	if err != nil {
		return err
	}
	if s.jqExpr != "" {
		if err := jq.Evaluate(bytes.NewReader(b), s.out, s.jqExpr); err != nil {
			return apperr.New(apperr.Usage, "--jq: %v", err)
		}
		return nil
	}
	if s.outTTY {
		var ind bytes.Buffer
		if json.Indent(&ind, b, "", "  ") == nil {
			b = ind.Bytes()
		}
	}
	_, err = fmt.Fprintf(s.out, "%s\n", b)
	return err
}

// printError writes an error: one JSON object on stderr with --json or --jq,
// otherwise a message and a hint.
func printError(w io.Writer, e *apperr.Error, asJSON bool) {
	if asJSON {
		body := obj{{"code", string(e.Code)}, {"message", e.Error()}}
		if e.Hint != "" {
			body = append(body, kv{"hint", e.Hint})
		}
		if e.Detail != "" {
			body = append(body, kv{"detail", e.Detail})
		}
		if e.Code == apperr.RateLimited {
			body = append(body, kv{"retry_after_seconds", e.RetryAfter})
		}
		b, _ := marshal(obj{{"schema_version", schemaVersion}, {"error", body}})
		fmt.Fprintf(w, "%s\n", b)
		return
	}
	fmt.Fprintf(w, "gh stars: %s\n", e.Error())
	if e.Detail != "" {
		fmt.Fprintf(w, "%s\n", e.Detail)
	}
	if e.Hint != "" {
		fmt.Fprintf(w, "%s\n", e.Hint)
	}
}

// clean makes a value safe for one TSV field: tabs and line breaks become spaces.
func clean(s string) string {
	if !strings.ContainsAny(s, "\t\r\n") {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\r', '\n':
			return ' '
		}
		return r
	}, s)
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
