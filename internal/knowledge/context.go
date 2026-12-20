package knowledge

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"ritam/internal/domain"
)

// ContextRequest asks for the knowledge to send with one delivery.
type ContextRequest struct {
	TaskID domain.TaskID
	// Text is what the delivery says: the content of every message it
	// carries.
	Text string
	// Limit is the most entries to return; 0 or less sets no limit.
	Limit int
	// Exclude holds the entries the recipient's session was shown, each
	// with the time it had last changed when it was shown (ChangedAt). None
	// is returned unless it changed since.
	Exclude map[domain.KnowledgeID]time.Time
	// ExcludeTitles are the titles of entries never to return: those
	// recorded from the messages the delivery carries, which hold the very
	// words searched for and would show the agent each message twice.
	ExcludeTitles []string
}

// The weights Context multiplies an entry's relevance by. An entry of the
// delivery's own task counts more than a project-wide one; a decision more
// than a finding, and a finding more than the task's description or a
// note; and a recent entry more than an old one (ageWeight).
const (
	taskWeight          = 1.5
	decisionWeight      = 1.3
	findingWeight       = 1.0
	otherCategoryWeight = 0.8
)

// agePeriod is how fast an entry's age weight falls from 1.5 toward 1: by
// e (to 1.18) every week since it last changed.
const agePeriod = 7 * 24 * time.Hour

// Context is the knowledge most relevant to what a delivery says, best
// first, at most r.Limit entries.
//
// The text's terms (Terms) are searched for in the entries of the task and
// the project-wide ones, and each entry found is scored by BM25 over its
// title and body (the repository's Rank), times its task, category and
// age weights. Of the entries whose titles are the same but for case,
// spacing and punctuation, only the one changed last is kept, before the
// entries the recipient was shown are left out: a session that holds the
// newest of them needs none of the older. Text with no term in it finds
// nothing.
//
// An error means the ranking could not be done, and nothing was found:
// ContextFor is the search to fall back to, so an agent is never sent less
// knowledge because the index failed.
func (s *Store) Context(ctx context.Context, r ContextRequest) ([]domain.KnowledgeHit, error) {
	terms := Terms(r.Text)
	if len(terms) == 0 {
		return nil, nil
	}
	found, err := s.repo.Rank(ctx, domain.KnowledgeRankQuery{TaskID: r.TaskID, Terms: terms})
	if err != nil {
		return nil, fmt.Errorf("knowledge: rank: %w", err)
	}
	now := time.Now()
	own := map[string]bool{}
	for _, t := range r.ExcludeTitles {
		own[t] = true
	}
	newest := map[string]domain.KnowledgeHit{}
	for _, h := range found {
		if h.Entry == nil || own[h.Entry.Title] {
			continue
		}
		h.Score *= weight(h.Entry, r.TaskID, now)
		key := sameTitle(h.Entry.Title)
		if kept, ok := newest[key]; ok && !changedLater(h.Entry, kept.Entry) {
			continue
		}
		newest[key] = h
	}
	hits := make([]domain.KnowledgeHit, 0, len(newest))
	for _, h := range newest {
		if at, ok := r.Exclude[h.Entry.ID]; ok && at.Equal(ChangedAt(h.Entry)) {
			continue
		}
		hits = append(hits, h)
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return changedLater(a.Entry, b.Entry)
	})
	if r.Limit > 0 && len(hits) > r.Limit {
		hits = hits[:r.Limit]
	}
	return hits, nil
}

// weight is what e's relevance is multiplied by, for a delivery of task at
// now.
func weight(e *domain.KnowledgeEntry, task domain.TaskID, now time.Time) float64 {
	w := categoryWeight(e.Category) * ageWeight(now.Sub(ChangedAt(e)))
	if e.TaskID != "" && e.TaskID == task {
		w *= taskWeight
	}
	return w
}

// categoryWeight ranks a decision above what agents found and tested, and
// those above the rest.
func categoryWeight(c domain.KnowledgeCategory) float64 {
	switch c {
	case domain.KnowledgeDecision:
		return decisionWeight
	case domain.KnowledgeTestResult, domain.KnowledgeInvestigation:
		return findingWeight
	default:
		return otherCategoryWeight
	}
}

// ageWeight is 1.5 for an entry changed just now, and falls toward 1 as
// it ages. A time in the future, from a clock set back, counts as now.
func ageWeight(age time.Duration) float64 {
	age = max(age, 0)
	return 1 + 0.5*math.Exp(-float64(age)/float64(agePeriod))
}

// ChangedAt is when e last changed: when it was updated, or created if it
// never was.
func ChangedAt(e *domain.KnowledgeEntry) time.Time {
	if e.UpdatedAt.IsZero() {
		return e.CreatedAt
	}
	return e.UpdatedAt
}

// changedLater reports whether a changed after b; between two changed at
// the same moment, the one with the greater id counts as later, so the
// choice never depends on the order they were found in.
func changedLater(a, b *domain.KnowledgeEntry) bool {
	at, bt := ChangedAt(a), ChangedAt(b)
	if !at.Equal(bt) {
		return at.After(bt)
	}
	return a.ID > b.ID
}

// sameTitle is title as two titles that say the same are compared: lower
// case, without punctuation, its words one space apart.
func sameTitle(title string) string {
	var words []string
	for _, w := range strings.Fields(strings.ToLower(title)) {
		if w = strings.Map(func(r rune) rune {
			if unicode.IsPunct(r) {
				return -1
			}
			return r
		}, w); w != "" {
			words = append(words, w)
		}
	}
	return strings.Join(words, " ")
}
