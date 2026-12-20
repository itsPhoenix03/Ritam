package storage

import (
	"context"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"

	"ritam/internal/domain"
)

// The in-process scorer ranks knowledge for the memory backend the way the
// SQLite backend's full-text index does: BM25 as FTS5 computes it
// (fts5_aux.c), over the entries' titles and bodies, with the same column
// weights, so a store kept in memory sends an agent the knowledge SQLite
// would. Its words are FTS5's unicode61 tokens (letters and digits, lower
// case), but they are not stemmed as the index's porter tokenizer stems
// them: here "cookies" does not find "cookie". The entries are this
// task's and the project-wide ones, a few thousand at most, scored on
// every call: they are in memory already.

// BM25's two parameters, as FTS5 has them: how fast a term's count stops
// adding to the score, and how much a long entry is marked down.
const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// The weights the SQLite query gives bm25 for an entry's title and body.
const (
	rankTitleWeight = 2.0
	rankBodyWeight  = 1.0
)

// minIDF is what FTS5 takes as a term's IDF when the term is in half the
// entries or more and its IDF would be zero or less: such a term still
// adds a little to an entry that holds it, never takes away.
const minIDF = 1e-6

// Rank scores, in process, the entries of q.TaskID and the project-wide
// ones that hold any of q.Terms.
func (r *MemKnowledgeRepository) Rank(_ context.Context, q domain.KnowledgeRankQuery) ([]domain.KnowledgeHit, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var docs []*domain.KnowledgeEntry
	for _, e := range r.entries {
		if e.TaskID == q.TaskID || e.TaskID == "" {
			docs = append(docs, e)
		}
	}
	hits := rankBM25(docs, q.Terms)
	for i := range hits {
		hits[i].Entry = hits[i].Entry.Clone()
	}
	return hits, nil
}

// rankBM25 scores each of docs that holds any of terms by BM25, the way
// FTS5's bm25 does: a term of several words is a phrase, and counts where
// its words come together in that order; its count in an entry is the
// title's times rankTitleWeight plus the body's times rankBodyWeight; an
// entry's length is its title's and body's words together, against the
// mean over docs.
func rankBM25(docs []*domain.KnowledgeEntry, terms []string) []domain.KnowledgeHit {
	var phrases [][]string
	for _, t := range terms {
		if p := ftsTokens(t); len(p) > 0 {
			phrases = append(phrases, p)
		}
	}
	if len(phrases) == 0 || len(docs) == 0 {
		return nil
	}
	type scored struct {
		e    *domain.KnowledgeEntry
		freq []float64
		size int
	}
	all := make([]scored, len(docs))
	holding := make([]int, len(phrases))
	words := 0
	for i, e := range docs {
		title, body := ftsTokens(e.Title), ftsTokens(e.Body)
		d := scored{e: e, freq: make([]float64, len(phrases)), size: len(title) + len(body)}
		for j, p := range phrases {
			d.freq[j] = rankTitleWeight*float64(phraseCount(title, p)) + rankBodyWeight*float64(phraseCount(body, p))
			if d.freq[j] > 0 {
				holding[j]++
			}
		}
		words += d.size
		all[i] = d
	}
	n := float64(len(docs))
	mean := float64(words) / n
	idf := make([]float64, len(phrases))
	for j, h := range holding {
		idf[j] = math.Log((n - float64(h) + 0.5) / (float64(h) + 0.5))
		if idf[j] <= 0 {
			idf[j] = minIDF
		}
	}
	var hits []domain.KnowledgeHit
	for _, d := range all {
		score, found := 0.0, false
		for j, f := range d.freq {
			if f == 0 {
				continue
			}
			// An entry that holds a term has words, so mean is above zero.
			found = true
			score += idf[j] * f * (bm25K1 + 1) / (f + bm25K1*(1-bm25B+bm25B*float64(d.size)/mean))
		}
		if found {
			hits = append(hits, domain.KnowledgeHit{Entry: d.e, Score: score})
		}
	}
	sortRanked(hits)
	return hits
}

// ftsTokens is s cut into words as FTS5's unicode61 tokenizer cuts it:
// runs of letters and digits, lower-cased.
func ftsTokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

// phraseCount is how many times the words of p come together, in order,
// in words.
func phraseCount(words, p []string) int {
	n := 0
	for i := 0; i+len(p) <= len(words); i++ {
		if slices.Equal(words[i:i+len(p)], p) {
			n++
		}
	}
	return n
}

// sortRanked orders hits best first, the newest first among equals and
// then by id, so a backend gives the same order every time.
func sortRanked(hits []domain.KnowledgeHit) {
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if !a.Entry.CreatedAt.Equal(b.Entry.CreatedAt) {
			return a.Entry.CreatedAt.After(b.Entry.CreatedAt)
		}
		return a.Entry.ID < b.Entry.ID
	})
}
