package acquire

import "context"

type IndexerUsage struct {
	Automatic   bool `json:"automatic"`
	Interactive bool `json:"interactive"`
	Feed        bool `json:"feed"`
}

func (s *Store) IndexerUsage(ctx context.Context, key string) (IndexerUsage, error) {
	var u IndexerUsage
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(u.automatic,1),coalesce(u.interactive,1),coalesce(u.feed,1)
		FROM indexer_configs i LEFT JOIN indexer_usage u ON u.indexer=i.indexer_key WHERE i.indexer_key=?`, key).
		Scan(&u.Automatic, &u.Interactive, &u.Feed)
	return u, err
}
func (s *Store) SetIndexerUsage(ctx context.Context, key string, u IndexerUsage) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO indexer_usage VALUES(?,?,?,?)
		ON CONFLICT(indexer) DO UPDATE SET automatic=excluded.automatic,interactive=excluded.interactive,feed=excluded.feed`,
		key, u.Automatic, u.Interactive, u.Feed)
	return err
}
