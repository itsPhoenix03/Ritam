package domain

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Pure acknowledgements.
//
// The prompts ask agents not to send thanks or acknowledgements, and they
// send them anyway: "Thanks, got it." Delivered, one costs its recipient a
// turn, or at least its bytes in the next one, for nothing the recipient
// can act on. Such a message is still recorded, so the history stays whole;
// it is marked (MetaAck) and its deliveries are dropped or made passive,
// as the orchestrator is set up.
//
// What an acknowledgement says is small, but a wrong guess hides what an
// agent meant to tell another, so the test is narrow: a short message of
// an informing type that opens with one of a few set phrases and adds
// nothing after them that could change the reader's work.

// MetaAck marks a recorded message the orchestrator took for a pure
// acknowledgement: its deliveries woke nobody.
const MetaAck = "ack"

// DefaultAckMaxBytes is the longest message that can be a pure
// acknowledgement unless the settings say otherwise.
const DefaultAckMaxBytes = 160

// ackRestChars is how much may follow the opening phrase, in characters
// of the normalised text: room for "thanks for the quick fix", not for a
// finding.
const ackRestChars = 60

// ackTypes are the only types an acknowledgement can have: those that ask
// nothing and settle nothing by their type.
var ackTypes = []MessageType{MsgInformation, MsgStatusUpdate, MsgAnswer}

// ackPhrases are the openings of an acknowledgement, lower case, without
// punctuation. "done" is not one: it usually reports finished work.
var ackPhrases = [][]string{
	{"ok"}, {"okay"}, {"thanks"}, {"thank", "you"}, {"got", "it"}, {"noted"}, {"acknowledged"}, {"ack"},
	{"understood"}, {"will", "do"}, {"sounds", "good"}, {"great"}, {"perfect"}, {"agreed"}, {"roger"},
	{"on", "it"}, {"copy", "that"},
}

// ackStopWords are words that, after the opening phrase, make a message
// more than an acknowledgement: it turns the reader's way ("but",
// "not"), reports work finished or failed ("done", "fixed", "fails"), asks
// for something ("please", "need"), or adds a point ("also"). Any of them
// keeps the message delivered: "Ok, done." ends a piece of work, and
// "Thanks, but the test still fails." is no thanks.
var ackStopWords = []string{
	"but", "however", "though", "although", "yet", "not", "no", "never", "nothing", "dont", "doesnt",
	"didnt", "isnt", "arent", "wasnt", "cant", "cannot", "couldnt", "wont", "wouldnt", "shouldnt",
	"wrong", "disagree", "instead", "except", "unless", "still",
	"done", "finished", "finish", "complete", "completed", "fixed", "implemented", "merged", "pushed",
	"committed", "passed", "passes", "passing", "failed", "fails", "failing", "broken", "error", "errors",
	"bug", "found", "changed", "added", "removed",
	"please", "can", "could", "would", "should", "need", "needs", "must", "let",
	"also", "additionally", "btw", "note", "fyi",
}

// IsPureAck reports whether m is a pure acknowledgement: a message that
// only says it was heard. closesRequest says whether the request ledger
// takes m as the answer to a request, which no acknowledgement may be:
// the asker is waiting for it. maxBytes bounds the message's trimmed
// content; 0 or less means DefaultAckMaxBytes.
//
// All of these must hold:
//
//   - its type is INFORMATION, STATUS_UPDATE or ANSWER, it asks for no
//     response, and it closes no request;
//   - it is an agent's: neither the human's nor one of the orchestrator's
//     notes;
//   - it names no change set and refers to no message (change=, refs=),
//     which the reader is meant to look at;
//   - its trimmed content is at most maxBytes, with no '?', no backtick
//     and no path (a word with '/' or '\' and a '.');
//   - lower-cased and stripped of punctuation, it is one of the phrases
//     in ackPhrases or starts with one, at most 60 characters follow it,
//     and none of what follows is a digit or one of ackStopWords.
func IsPureAck(m *Message, closesRequest bool, maxBytes int) bool {
	if m == nil || !slices.Contains(ackTypes, m.Type) || m.RequiresResponse || closesRequest {
		return false
	}
	if m.FromAgent == HumanAgentID || FromOrchestrator(m) {
		return false
	}
	if len(m.Refs) > 0 || m.Metadata[MetaChange] != "" {
		return false
	}
	if maxBytes <= 0 {
		maxBytes = DefaultAckMaxBytes
	}
	text := strings.TrimSpace(m.Content)
	if text == "" || len(text) > maxBytes || strings.ContainsAny(text, "?`") || hasPathWord(text) {
		return false
	}
	words := ackWords(text)
	for _, phrase := range ackPhrases {
		if len(words) < len(phrase) || !slices.Equal(words[:len(phrase)], phrase) {
			continue
		}
		rest := words[len(phrase):]
		return utf8.RuneCountInString(strings.Join(rest, " ")) <= ackRestChars && plainRest(rest)
	}
	return false
}

// hasPathWord reports whether a word of text looks like a path: it has a
// '/' or a '\' and a '.'.
func hasPathWord(text string) bool {
	for _, w := range strings.Fields(text) {
		if strings.ContainsAny(w, `/\`) && strings.Contains(w, ".") {
			return true
		}
	}
	return false
}

// ackWords is text lower-cased and split into words, its punctuation
// dropped: an apostrophe joins the word it is in ("don't" is "dont"), and
// any other mark separates words.
func ackWords(text string) []string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		switch {
		case r == '\'' || r == '’':
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	return strings.Fields(b.String())
}

// plainRest reports whether what follows an acknowledgement's opening adds
// nothing the reader must act on: no number and no stop word.
func plainRest(rest []string) bool {
	for _, w := range rest {
		if slices.Contains(ackStopWords, w) || strings.ContainsFunc(w, unicode.IsDigit) {
			return false
		}
	}
	return true
}
