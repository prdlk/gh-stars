package ghapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/auth"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/clock"
)

// EnvFixtures makes the client replay recorded responses from a directory.
const EnvFixtures = "GH_STARS_API_FIXTURES"

// EnvRecord makes the client record every response into a directory.
const EnvRecord = "GH_STARS_RECORD"

// ErrTimeout is a GraphQL 502, 504 or client timeout: the query took too long.
var ErrTimeout = errors.New("graphql request timed out")

const (
	lowRemaining  = 50
	maxLimitWait  = 10 * time.Minute
	shortLimit    = 60 * time.Second
	pacingFactor  = 0.4
	clientTimeout = 30 * time.Second
)

type rateState struct {
	known     bool
	remaining int
	reset     time.Time
}

// Client is the GitHub API client. It is not safe for concurrent use: all
// requests are sequential by design (PLAN.md section 4.2).
type Client struct {
	host     string
	restBase string
	gqlURL   string
	http     *http.Client
	clock    clock.Clock
	// Warn receives one-line notices about waits and retries; may be nil.
	Warn func(string)

	// Request counters and the last known remaining budget.
	RESTRequests    int
	GraphQLRequests int
	rest, gql       rateState
}

// New builds a client for host. GH_STARS_API_FIXTURES replaces the network with
// recorded responses; GH_STARS_RECORD records real ones.
func New(host string, clk clock.Clock) (*Client, error) {
	opts := api.ClientOptions{Host: host, Timeout: clientTimeout}
	if dir := os.Getenv(EnvFixtures); dir != "" {
		rt, err := NewReplay(dir)
		if err != nil {
			return nil, err
		}
		opts.Transport = rt
		opts.AuthToken = "fixture"
	} else if dir := os.Getenv(EnvRecord); dir != "" {
		opts.Transport = NewRecorder(dir, http.DefaultTransport)
	}
	hc, err := api.NewHTTPClient(opts)
	if err != nil {
		if strings.Contains(err.Error(), "authentication token not found") {
			return nil, apperr.New(apperr.Auth, "No GitHub token for %s.", host).WithHint("Run: gh auth login")
		}
		return nil, err
	}
	restBase, gqlURL := endpoints(host)
	return &Client{host: host, restBase: restBase, gqlURL: gqlURL, http: hc, clock: clk}, nil
}

func endpoints(host string) (string, string) {
	switch {
	case host == "github.com":
		return "https://api.github.com/", "https://api.github.com/graphql"
	case host == "github.localhost":
		return "http://api.github.localhost/", "http://api.github.localhost/graphql"
	case auth.IsTenancy(host):
		return "https://api." + host + "/", "https://api." + host + "/graphql"
	default:
		return "https://" + host + "/api/v3/", "https://" + host + "/api/graphql"
	}
}

// Remaining returns the last known REST and GraphQL budgets, -1 when unknown.
func (c *Client) Remaining() (rest, graphql int) {
	rest, graphql = -1, -1
	if c.rest.known {
		rest = c.rest.remaining
	}
	if c.gql.known {
		graphql = c.gql.remaining
	}
	return
}

func (c *Client) warn(format string, args ...any) {
	if c.Warn != nil {
		c.Warn(fmt.Sprintf(format, args...))
	}
}

type response struct {
	status int
	header http.Header
	body   []byte
}

// preflight stops or waits when the primary budget is nearly spent.
func (c *Client) preflight(ctx context.Context, st *rateState) error {
	if !st.known || st.remaining >= lowRemaining {
		return nil
	}
	wait := st.reset.Sub(c.clock.Now())
	if wait <= 0 {
		st.known = false
		return nil
	}
	if wait < shortLimit {
		c.warn("rate limit nearly spent; waiting %s for the reset", wait.Round(time.Second))
		if err := c.clock.Sleep(ctx, wait+time.Second); err != nil {
			return err
		}
		st.known = false
		return nil
	}
	return rateLimited(wait, "The GitHub API rate limit is nearly spent.")
}

func rateLimited(wait time.Duration, msg string) error {
	e := apperr.New(apperr.RateLimited, "%s", msg)
	e.RetryAfter = int(wait.Round(time.Second) / time.Second)
	e.Hint = fmt.Sprintf("Retry in %s; the next sync continues where this one stopped.", wait.Round(time.Second))
	return e
}

func (c *Client) note(st *rateState, h http.Header) {
	rem, err1 := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	reset, err2 := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if err1 == nil && err2 == nil {
		st.known, st.remaining, st.reset = true, rem, time.Unix(reset, 0)
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isRateLimitResponse(status int, h http.Header, body []byte) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	if status != http.StatusForbidden {
		return false
	}
	return h.Get("Retry-After") != "" || h.Get("X-RateLimit-Remaining") == "0" ||
		bytes.Contains(bytes.ToLower(body), []byte("rate limit"))
}

// limitWait is the wait after the n-th consecutive secondary-limit response.
func (c *Client) limitWait(h http.Header, n int) time.Duration {
	if s := h.Get("Retry-After"); s != "" {
		if secs, err := strconv.Atoi(s); err == nil {
			return time.Duration(secs) * time.Second
		}
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			if w := time.Unix(reset, 0).Sub(c.clock.Now()); w > 0 {
				return w + time.Second
			}
			return time.Second
		}
	}
	return shortLimit << (n - 1)
}

// do sends a request built by mk with retries for network errors, server errors
// and rate limits. With rawTimeout, a 502, 504 or client timeout returns
// ErrTimeout at once so the caller can shrink its batch.
func (c *Client) do(ctx context.Context, graphql bool, mk func() (*http.Request, error), rawTimeout bool) (*response, error) {
	st := &c.rest
	if graphql {
		st = &c.gql
	}
	netFails, limitFails := 0, 0
	retryNet := func(cause string) error {
		netFails++
		if netFails > 3 {
			return apperr.New(apperr.Network, "GitHub API unreachable: %s", cause)
		}
		d := time.Duration(1<<netFails) * time.Second
		c.warn("%s; retrying in %s", cause, d)
		return c.clock.Sleep(ctx, d)
	}
	for {
		if err := c.preflight(ctx, st); err != nil {
			return nil, err
		}
		req, err := mk()
		if err != nil {
			return nil, err
		}
		req = req.WithContext(ctx)
		start := c.clock.Now()
		resp, err := c.http.Do(req)
		if graphql {
			c.GraphQLRequests++
		} else {
			c.RESTRequests++
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if rawTimeout && isTimeout(err) {
				return nil, ErrTimeout
			}
			if err := retryNet(err.Error()); err != nil {
				return nil, err
			}
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err := retryNet(err.Error()); err != nil {
				return nil, err
			}
			continue
		}
		c.note(st, resp.Header)
		if graphql {
			if err := c.clock.Sleep(ctx, time.Duration(float64(c.clock.Now().Sub(start))*pacingFactor)); err != nil {
				return nil, err
			}
		}
		switch s := resp.StatusCode; {
		case s == http.StatusUnauthorized:
			return nil, apperr.New(apperr.Auth, "GitHub rejected the token (HTTP 401).").WithHint("Run: gh auth login")
		case isRateLimitResponse(s, resp.Header, body):
			limitFails++
			wait := c.limitWait(resp.Header, limitFails)
			if limitFails >= 4 || wait > maxLimitWait {
				return nil, rateLimited(wait, "GitHub's rate limit stopped the run.")
			}
			c.warn("rate limited (HTTP %d); waiting %s", s, wait.Round(time.Second))
			if err := c.clock.Sleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		case rawTimeout && (s == http.StatusBadGateway || s == http.StatusGatewayTimeout):
			return nil, ErrTimeout
		case s >= 500:
			if err := retryNet(fmt.Sprintf("HTTP %d", s)); err != nil {
				return nil, err
			}
			continue
		}
		return &response{status: resp.StatusCode, header: resp.Header, body: body}, nil
	}
}

func apiError(r *response, what string) error {
	var b struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(r.body, &b)
	if b.Message == "" {
		b.Message = http.StatusText(r.status)
	}
	return apperr.New(apperr.API, "%s: HTTP %d: %s", what, r.status, b.Message)
}

func (c *Client) restGet(ctx context.Context, path, accept, etag string) (*response, error) {
	return c.do(ctx, false, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodGet, c.restBase+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", accept)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		return req, nil
	}, false)
}

type gqlError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

// graphql runs a query and returns its data. Errors of type NOT_FOUND are
// returned with the data, because nodes(ids:) reports a missing node that way.
func (c *Client) graphql(ctx context.Context, query string, vars map[string]any, rawTimeout bool) (json.RawMessage, []gqlError, error) {
	payload, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return nil, nil, err
	}
	for attempt := 1; ; attempt++ {
		r, err := c.do(ctx, true, func() (*http.Request, error) {
			req, err := http.NewRequest(http.MethodPost, c.gqlURL, bytes.NewReader(payload))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			return req, nil
		}, rawTimeout)
		if err != nil {
			return nil, nil, err
		}
		if r.status != http.StatusOK {
			return nil, nil, apiError(r, "GraphQL")
		}
		var body struct {
			Data   json.RawMessage `json:"data"`
			Errors []gqlError      `json:"errors"`
		}
		if err := json.Unmarshal(r.body, &body); err != nil {
			return nil, nil, apperr.New(apperr.API, "GraphQL: unreadable response: %v", err)
		}
		var other []string
		limited := false
		for _, e := range body.Errors {
			switch e.Type {
			case "NOT_FOUND":
			case "RATE_LIMITED", "RATE_LIMIT":
				limited = true
			default:
				other = append(other, e.Message)
			}
		}
		if limited {
			wait := c.gql.reset.Sub(c.clock.Now()) + time.Second
			if !c.gql.known || wait <= 0 {
				wait = shortLimit << (attempt - 1)
			}
			if attempt >= 4 || wait > maxLimitWait {
				return nil, nil, rateLimited(wait, "GitHub's GraphQL rate limit stopped the run.")
			}
			c.warn("GraphQL rate limited; waiting %s", wait.Round(time.Second))
			if err := c.clock.Sleep(ctx, wait); err != nil {
				return nil, nil, err
			}
			continue
		}
		if len(other) > 0 {
			return nil, nil, apperr.New(apperr.API, "GraphQL: %s", strings.Join(other, "; "))
		}
		return body.Data, body.Errors, nil
	}
}

var nextLinkRE = regexp.MustCompile(`<[^>]+>;\s*rel="next"`)

// Viewer returns the login of the token's user.
func (c *Client) Viewer(ctx context.Context) (string, error) {
	r, err := c.restGet(ctx, "user", "application/vnd.github+json", "")
	if err != nil {
		return "", err
	}
	if r.status != http.StatusOK {
		return "", apiError(r, "GET user")
	}
	var u struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(r.body, &u); err != nil || u.Login == "" {
		return "", apperr.New(apperr.API, "GET user: no login in response")
	}
	return u.Login, nil
}

// StarredPage returns page n (1-based) of the viewer's stars, newest first.
func (c *Client) StarredPage(ctx context.Context, n int) (StarPage, error) {
	q := url.Values{"per_page": {"100"}, "sort": {"created"}, "direction": {"desc"}, "page": {strconv.Itoa(n)}}
	r, err := c.restGet(ctx, "user/starred?"+q.Encode(), "application/vnd.github.star+json", "")
	if err != nil {
		return StarPage{}, err
	}
	if r.status != http.StatusOK {
		return StarPage{}, apiError(r, "GET user/starred")
	}
	var p StarPage
	if err := json.Unmarshal(r.body, &p.Items); err != nil {
		return StarPage{}, apperr.New(apperr.API, "GET user/starred: unreadable response: %v", err)
	}
	p.HasNext = nextLinkRE.MatchString(r.header.Get("Link"))
	return p, nil
}

const starredStateQuery = `query StarredState($ids: [ID!]!) {
  rateLimit { cost remaining resetAt }
  nodes(ids: $ids) { ... on Repository { id viewerHasStarred } }
}`

// StarredState returns viewerHasStarred for each id that still resolves to a
// repository. An id that is absent from the map is deleted or not visible.
func (c *Client) StarredState(ctx context.Context, ids []string) (map[string]bool, error) {
	data, _, err := c.graphql(ctx, starredStateQuery, map[string]any{"ids": ids}, false)
	if err != nil {
		return nil, err
	}
	var d struct {
		Nodes []*struct {
			ID               string `json:"id"`
			ViewerHasStarred bool   `json:"viewerHasStarred"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, apperr.New(apperr.API, "StarredState: unreadable response: %v", err)
	}
	out := make(map[string]bool, len(ids))
	for _, n := range d.Nodes {
		if n != nil && n.ID != "" {
			out[n.ID] = n.ViewerHasStarred
		}
	}
	return out, nil
}

// Counts returns the number of REST and GraphQL requests sent.
func (c *Client) Counts() (rest, graphql int) { return c.RESTRequests, c.GraphQLRequests }
