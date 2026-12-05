package ghapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Fixture is one recorded exchange, stored as testdata/api/<scenario>/NNN.json.
//
// A request matches on method, path (with the query sorted) and, for GraphQL,
// the operation name. When Variables is set, the request's variables must be
// equal to it. Fixtures with the same match form a queue: each request takes the
// next one and the last one repeats.
type Fixture struct {
	Request struct {
		Method    string          `json:"method"`
		Path      string          `json:"path"`
		Operation string          `json:"operation,omitempty"`
		Variables json.RawMessage `json:"variables,omitempty"`
	} `json:"request"`
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers,omitempty"`
		Body    json.RawMessage   `json:"body,omitempty"`
		Text    *string           `json:"text,omitempty"`
	} `json:"response"`
}

type replay struct {
	mu     sync.Mutex
	queues map[string][]*Fixture
	next   map[string]int
}

// NewReplay serves the fixtures in dir instead of the network.
func NewReplay(dir string) (http.RoundTripper, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no fixtures in %s", dir)
	}
	sort.Strings(files)
	r := &replay{queues: map[string][]*Fixture{}, next: map[string]int{}}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var fx Fixture
		if err := json.Unmarshal(b, &fx); err != nil {
			return nil, fmt.Errorf("fixture %s: %w", f, err)
		}
		k := matchKey(fx.Request.Method, fx.Request.Path, fx.Request.Operation, canonical(fx.Request.Variables))
		r.queues[k] = append(r.queues[k], &fx)
	}
	return r, nil
}

var operationRE = regexp.MustCompile(`^\s*(?:query|mutation)\s+([A-Za-z0-9_]+)`)

func matchKey(method, path, op, vars string) string {
	return method + " " + path + " " + op + " " + vars
}

func canonical(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// normPath strips the GHES /api/v3 and /api prefixes and sorts the query.
func normPath(req *http.Request) string {
	p := req.URL.Path
	p = strings.TrimPrefix(p, "/api/v3")
	if p == "/api/graphql" {
		p = "/graphql"
	}
	if q := req.URL.Query(); len(q) > 0 {
		p += "?" + q.Encode()
	}
	return p
}

func requestShape(req *http.Request) (method, path, op, vars string, err error) {
	method, path = req.Method, normPath(req)
	if req.Body == nil || req.Method != http.MethodPost {
		return
	}
	b, err := io.ReadAll(req.Body)
	if err != nil {
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(b))
	var g struct {
		Query     string          `json:"query"`
		Variables json.RawMessage `json:"variables"`
	}
	if json.Unmarshal(b, &g) == nil {
		if m := operationRE.FindStringSubmatch(g.Query); m != nil {
			op = m[1]
		}
		vars = canonical(g.Variables)
	}
	return
}

func (r *replay) RoundTrip(req *http.Request) (*http.Response, error) {
	method, path, op, vars, err := requestShape(req)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	k := matchKey(method, path, op, vars)
	q := r.queues[k]
	if len(q) == 0 {
		k = matchKey(method, path, op, "")
		q = r.queues[k]
	}
	var fx *Fixture
	if len(q) > 0 {
		i := r.next[k]
		if i >= len(q) {
			i = len(q) - 1
		}
		fx = q[i]
		r.next[k] = i + 1
	}
	r.mu.Unlock()

	resp := &http.Response{Request: req, Header: http.Header{}, ProtoMajor: 1, ProtoMinor: 1}
	if fx == nil {
		resp.StatusCode = http.StatusTeapot
		resp.Header.Set("Content-Type", "application/json")
		msg, _ := json.Marshal(map[string]string{"message": fmt.Sprintf("no fixture for %s %s %s", method, path, op)})
		resp.Body = io.NopCloser(bytes.NewReader(msg))
		return resp, nil
	}
	resp.StatusCode = fx.Response.Status
	resp.Status = fmt.Sprintf("%d %s", fx.Response.Status, http.StatusText(fx.Response.Status))
	for h, v := range fx.Response.Headers {
		resp.Header.Set(h, v)
	}
	var body []byte
	if fx.Response.Text != nil {
		body = []byte(*fx.Response.Text)
		if resp.Header.Get("Content-Type") == "" {
			resp.Header.Set("Content-Type", "text/plain; charset=utf-8")
		}
	} else {
		body = fx.Response.Body
		if resp.Header.Get("Content-Type") == "" {
			resp.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	return resp, nil
}

type recorder struct {
	dir  string
	rt   http.RoundTripper
	mu   sync.Mutex
	next int
}

// NewRecorder records every exchange into dir as fixtures. Only the headers the
// client reads are kept, so no credential reaches the files.
func NewRecorder(dir string, rt http.RoundTripper) http.RoundTripper {
	return &recorder{dir: dir, rt: rt}
}

var keptHeaders = []string{"Link", "ETag", "Retry-After", "X-RateLimit-Remaining", "X-RateLimit-Reset", "Content-Type"}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	method, path, op, vars, err := requestShape(req)
	if err != nil {
		return nil, err
	}
	resp, err := r.rt.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))

	var fx Fixture
	fx.Request.Method, fx.Request.Path, fx.Request.Operation = method, path, op
	if vars != "" {
		fx.Request.Variables = json.RawMessage(vars)
	}
	fx.Response.Status = resp.StatusCode
	fx.Response.Headers = map[string]string{}
	for _, h := range keptHeaders {
		if v := resp.Header.Get(h); v != "" {
			fx.Response.Headers[h] = v
		}
	}
	if json.Valid(body) && strings.Contains(resp.Header.Get("Content-Type"), "json") {
		fx.Response.Body = body
	} else {
		s := string(body)
		fx.Response.Text = &s
	}
	out, err := json.MarshalIndent(fx, "", "  ")
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.next++
	n := r.next
	r.mu.Unlock()
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(r.dir, fmt.Sprintf("%03d.json", n)), append(out, '\n'), 0o644); err != nil {
		return nil, err
	}
	return resp, nil
}
