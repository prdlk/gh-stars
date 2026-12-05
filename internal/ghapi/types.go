// Package ghapi talks to the GitHub REST and GraphQL APIs: the star list, the
// hydrate query, the README fallback, retries, rate limits and pacing.
package ghapi

import "context"

// API is the seam the syncer and the fetch command use (PLAN.md section 2).
type API interface {
	Viewer(ctx context.Context) (login string, err error)
	StarredPage(ctx context.Context, page int) (StarPage, error)
	StarredState(ctx context.Context, nodeIDs []string) (map[string]bool, error)
	Hydrate(ctx context.Context, nodeIDs []string, withReadme bool) (HydratePage, error)
	Readme(ctx context.Context, owner, name, etag string) (Readme, error)
	Repo(ctx context.Context, owner, name string) (RepoFull, error)
}

// Star is one item of GET /user/starred with the star media type.
type Star struct {
	StarredAt string   `json:"starred_at"`
	Repo      RESTRepo `json:"repo"`
}

// RESTRepo holds the repository fields the list pass stores.
type RESTRepo struct {
	ID       int64  `json:"id"`
	NodeID   string `json:"node_id"`
	FullName string `json:"full_name"`
	Name     string `json:"name"`
	Owner    struct {
		Login string `json:"login"`
	} `json:"owner"`
	HTMLURL         string   `json:"html_url"`
	Description     *string  `json:"description"`
	Homepage        *string  `json:"homepage"`
	StargazersCount int      `json:"stargazers_count"`
	ForksCount      int      `json:"forks_count"`
	Language        *string  `json:"language"`
	Topics          []string `json:"topics"`
	License         *struct {
		SPDXID string `json:"spdx_id"`
	} `json:"license"`
	Archived      bool    `json:"archived"`
	Fork          bool    `json:"fork"`
	Private       bool    `json:"private"`
	DefaultBranch string  `json:"default_branch"`
	CreatedAt     *string `json:"created_at"`
	PushedAt      *string `json:"pushed_at"`
}

// StarPage is one page of the star list.
type StarPage struct {
	Items   []Star
	HasNext bool
}

// Lang is one language of a repository with its size.
type Lang struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// ReadmeBlob is a README found by the GraphQL aliases.
type ReadmeBlob struct {
	Path        string
	OID         string
	ByteSize    int64
	IsBinary    bool
	IsTruncated bool
	Text        string
}

// Detail is what the hydrate query adds to a repository.
type Detail struct {
	NodeID           string
	NameWithOwner    string
	ViewerHasStarred bool
	PushedAt         *string
	PrimaryLanguage  *string
	Languages        []Lang
	ReleaseTag       *string
	ReleaseAt        *string
	DefaultBranch    *string
	LastCommitAt     *string
	// Readme is nil when none of the four names exists, or when the README was not requested.
	Readme *ReadmeBlob
}

// HydratePage maps node IDs to their details. A requested ID that is absent was
// null in the response: deleted, or no longer visible.
type HydratePage struct {
	Found map[string]Detail
}

// Readme is the result of the REST README endpoint.
type Readme struct {
	Status int // 200, 304 or 404
	Text   []byte
	ETag   string
}

// RepoFull is a repository read by the Repo query, for fetch.
type RepoFull struct {
	Detail
	DatabaseID     int64
	Owner          string
	Name           string
	URL            string
	Description    *string
	HomepageURL    *string
	StargazerCount int
	ForkCount      int
	IsArchived     bool
	IsFork         bool
	IsPrivate      bool
	CreatedAt      *string
	Topics         []string
	LicenseSPDX    *string
}
