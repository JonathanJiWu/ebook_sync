package testbooks

import "database/sql"

// Copies fills a library's database with n books like one that is there, with
// all versions of it: enough to see what a large library costs. The copies
// have no files.
func Copies(db *sql.DB, bookID string, n int) error {
	for _, table := range []string{
		`books(book_id, status, current_rev, created_at, updated_at, title, sort_title, authors)
			SELECT printf('%08x-0000-4000-8000-000000000000', i), status, current_rev, created_at, updated_at, title, sort_title, authors FROM books, n`,
		`revisions(book_id, rev, content_rev, metadata_rev, state, source_sha256, artifact_sha256, artifact_size, artifact_format, text_sha256, text_chars, minhash, idempotency_key, created_at, record_json)
			SELECT printf('%08x-0000-4000-8000-000000000000', i), rev, content_rev, metadata_rev, state, 'none', 'none', 0, artifact_format, 'none', 0, '', '', created_at,
			json_set(record_json, '$.book_id', printf('%08x-0000-4000-8000-000000000000', i)) FROM revisions, n`,
	} {
		if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) INSERT INTO `+table+` WHERE book_id = ?`, n, bookID); err != nil {
			return err
		}
	}
	return nil
}
