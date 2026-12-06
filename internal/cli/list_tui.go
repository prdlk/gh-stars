package cli

import (
	"context"
	"fmt"

	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/search"
	"github.com/prdlk/gh-stars/internal/store"
	"github.com/prdlk/gh-stars/internal/tui"
)

func runListTUI(ctx context.Context, s *ioStreams, db *store.DB, acct paths.Account, p *search.Page, sortField string, asc bool) error {
	login, _ := db.Meta(ctx, "login")
	if login == "" {
		login = acct.Login
	}
	ft := &fetcher{acct: acct, db: db}
	return tui.RunList(ctx, s.in, s.out, tui.ListOptions{
		Header: fmt.Sprintf("gh stars · %s@%s", login, acct.Host),
		Repos:  p.Items,
		Sort:   sortField,
		Asc:    asc,
		Load: func(ctx context.Context, r *store.Repo) (*tui.Detail, error) {
			f, err := loadStored(ctx, db, r)
			if err != nil {
				return nil, err
			}
			return toDetail(f), nil
		},
		Refresh: fetchRefresher(ft, acct.Host),
		Open:    openURL(s),
	})
}
