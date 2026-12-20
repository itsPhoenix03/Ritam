package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ritam/internal/domain"
)

// Rank finds the entries through the full-text index (migration 12) and
// scores them with FTS5's bm25, the title weighted 2 and the body 1; the
// other columns are only kept for reading the table by hand. bm25 is
// lower for a better match, so it is negated.
func (r *sqlKnowledge) Rank(ctx context.Context, q domain.KnowledgeRankQuery) ([]domain.KnowledgeHit, error) {
	match := ftsQuery(q.Terms)
	if match == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT k.data, -bm25(knowledge_fts, 0, 0, 0, 2.0, 1.0)
		FROM knowledge_fts JOIN knowledge k ON k.seq = knowledge_fts.rowid
		WHERE knowledge_fts MATCH ? AND (k.task_id = ? OR k.task_id = '')`,
		match, string(q.TaskID))
	if err != nil {
		return nil, fmt.Errorf("sqlite: rank knowledge: %w", err)
	}
	defer rows.Close()
	hits := []domain.KnowledgeHit{}
	for rows.Next() {
		var data string
		var score float64
		if err := rows.Scan(&data, &score); err != nil {
			return nil, fmt.Errorf("sqlite: rank knowledge: %w", err)
		}
		e := new(domain.KnowledgeEntry)
		if err := json.Unmarshal([]byte(data), e); err != nil {
			return nil, fmt.Errorf("sqlite: decode knowledge entry: %w", err)
		}
		hits = append(hits, domain.KnowledgeHit{Entry: e, Score: score})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: rank knowledge: %w", err)
	}
	sortRanked(hits)
	return hits, nil
}

// ftsQuery is terms as an FTS5 query that matches a row holding any of
// them. The terms come from what agents wrote, so each is one quoted
// string with every '"' in it doubled: FTS5 then reads all of it as text
// to find, a phrase of the words in it, and an OR, a NEAR, a '*', a '^', a
// column filter or a parenthesis in a term is only text (a term with no
// word in it is an empty phrase, which finds nothing).
func ftsQuery(terms []string) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	return strings.Join(parts, " OR ")
}
