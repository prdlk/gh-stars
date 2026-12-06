package classify

import (
	"context"

	"github.com/prdlk/gh-stars/internal/store"
)

// RefreshExcerpts recomputes every excerpt when the stored cleaner version is
// older than CleanerVersion.
func RefreshExcerpts(ctx context.Context, db *store.DB) error {
	v, err := db.MetaInt(ctx, "cleaner_version")
	if err != nil || v >= CleanerVersion {
		return err
	}
	texts, err := db.ReadmeTexts(ctx)
	if err != nil {
		return err
	}
	ex := make(map[int64]string, len(texts))
	for id, t := range texts {
		ex[id] = Clean(t)
	}
	return db.SetExcerpts(ctx, ex, CleanerVersion)
}
