package server

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const recallRRFK = 60
const recallStrictMaxResults = 6
const recallStrictMinRelativeScore = 0.3

type recallRankedHit struct {
	Entry      archivedEntry
	Score      float64
	Overlap    int
	Entity     bool
	StrictSeen map[string]bool
}

func recallQueryVariants(original, rewritten string) []string {
	var variants []string
	seen := map[string]bool{}
	for _, raw := range append([]string{original}, strings.Split(rewritten, "\n")...) {
		query := strings.TrimSpace(strings.TrimLeft(raw, "-•*0123456789. )\t"))
		key := strings.ToLower(query)
		if query == "" || seen[key] {
			continue
		}
		seen[key] = true
		variants = append(variants, query)
	}
	return variants
}

func recallEntityTokens(query string) []string {
	var out []string
	seen := map[string]bool{}
	var token strings.Builder
	flush := func() {
		value := strings.Trim(token.String(), ".-/\\_`'\"()[]{}:,;!?，。；！？")
		token.Reset()
		if value == "" || seen[value] {
			return
		}
		isEntity := strings.ContainsAny(value, "./\\_0123456789")
		for _, r := range value {
			if unicode.IsUpper(r) {
				isEntity = true
				break
			}
		}
		if isEntity {
			seen[value] = true
			out = append(out, value)
		}
	}
	for _, r := range query {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_./\\-`'\"", r) {
			token.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func recallLiveSummary(ws *workspace, sessionID string) string {
	if ws == nil || ws.store == nil || sessionID == "" {
		return ""
	}
	session, err := ws.store.GetSession(sessionID)
	if err != nil || session.SummaryMessageID == "" {
		return ""
	}
	messages, err := ws.store.ListMessagesMeta(sessionID)
	if err != nil {
		return ""
	}
	for _, message := range messages {
		if message.ID == session.SummaryMessageID && message.IsSummary {
			return messageText(message)
		}
	}
	return ""
}

func recallStrictTerms(query string) []string {
	fields := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(query)), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",，。;；", r)
	})
	seen := map[string]bool{}
	var terms []string
	add := func(term string) {
		if term != "" && !seen[term] {
			seen[term] = true
			terms = append(terms, term)
		}
	}
	for _, field := range fields {
		var latin strings.Builder
		var han []rune
		flushLatin := func() {
			add(strings.Trim(latin.String(), "._/\\-"))
			latin.Reset()
		}
		flushHan := func() {
			for i := 0; i+1 < len(han); i++ {
				add(string(han[i : i+2]))
			}
			han = nil
		}
		for _, r := range field {
			if unicode.Is(unicode.Han, r) {
				flushLatin()
				han = append(han, r)
				continue
			}
			if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._/\\-", r) {
				flushHan()
				latin.WriteRune(r)
				continue
			}
			flushHan()
			flushLatin()
		}
		flushHan()
		flushLatin()
	}
	return terms
}

func rankRecallEntries(entries []archivedEntry, queries []string, maxResults int, liveSummary string, strict bool) []recallRankedHit {
	if maxResults <= 0 {
		maxResults = 5
	}
	if maxResults > 8 && !strict {
		maxResults = 8
	}
	if strict && maxResults > recallStrictMaxResults {
		maxResults = recallStrictMaxResults
	}
	if len(queries) == 0 || len(entries) == 0 {
		return nil
	}
	singleEntityQuery := false
	if len(queries) == 1 {
		singleEntityQuery = len(recallStrictTerms(queries[0])) == 1 && len(recallEntityTokens(queries[0])) > 0
	}
	hits := make(map[int]*recallRankedHit, len(entries))
	for i, entry := range entries {
		if utf8.RuneCountInString(entry.Text) >= 40 && liveSummary != "" && strings.Contains(liveSummary, entry.Text) {
			continue
		}
		hits[i] = &recallRankedHit{Entry: entry, StrictSeen: map[string]bool{}}
	}
	for _, query := range queries {
		terms := recallTerms(query)
		strictTerms := recallStrictTerms(query)
		entities := recallEntityTokens(query)
		if len(terms) > 0 {
			type scoredEntry struct {
				index int
				score int
			}
			var ranked []scoredEntry
			for i, hit := range hits {
				text := strings.ToLower(hit.Entry.Text)
				matched := map[string]bool{}
				for _, term := range terms {
					if strings.Contains(text, strings.ToLower(term)) {
						matched[term] = true
					}
				}
				for _, term := range strictTerms {
					if strings.Contains(text, term) && !hit.StrictSeen[term] {
						hit.StrictSeen[term] = true
						hit.Overlap++
					}
				}
				if len(matched) > 0 {
					ranked = append(ranked, scoredEntry{index: i, score: len(matched)})
				}
			}
			sort.SliceStable(ranked, func(i, j int) bool {
				if ranked[i].score != ranked[j].score {
					return ranked[i].score > ranked[j].score
				}
				return hits[ranked[i].index].Entry.Turn < hits[ranked[j].index].Entry.Turn
			})
			for rank, item := range ranked {
				hits[item.index].Score += 1 / float64(recallRRFK+rank+1)
			}
		}
		if len(entities) > 0 {
			type entityEntry struct {
				index int
				count int
			}
			var ranked []entityEntry
			for i, hit := range hits {
				count := 0
				for _, entity := range entities {
					if strings.Contains(hit.Entry.Text, entity) {
						count++
					}
				}
				if count > 0 {
					hit.Entity = true
					ranked = append(ranked, entityEntry{index: i, count: count})
				}
			}
			sort.SliceStable(ranked, func(i, j int) bool {
				if ranked[i].count != ranked[j].count {
					return ranked[i].count > ranked[j].count
				}
				return hits[ranked[i].index].Entry.Turn < hits[ranked[j].index].Entry.Turn
			})
			for rank, item := range ranked {
				hits[item.index].Score += 1 / float64(recallRRFK+rank+1)
			}
		}
	}
	var ranked []recallRankedHit
	for _, hit := range hits {
		if hit.Score == 0 || (strict && hit.Overlap < 2 && !(singleEntityQuery && hit.Entity && hit.Overlap == 1)) {
			continue
		}
		ranked = append(ranked, *hit)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		return ranked[i].Entry.Turn < ranked[j].Entry.Turn
	})
	if strict && len(ranked) > 0 {
		cutoff := ranked[0].Score * recallStrictMinRelativeScore
		keep := ranked[:0]
		for _, hit := range ranked {
			if hit.Score >= cutoff {
				keep = append(keep, hit)
			}
		}
		ranked = keep
	}
	if len(ranked) > maxResults {
		ranked = ranked[:maxResults]
	}
	return ranked
}

func (ws *workspace) passiveRecallBlock(sessionID string, queries []string, messages []LLMMessage, contextWindow int64, fixedTokens int64) string {
	if contextWindow <= 0 {
		return ""
	}
	used := fixedTokens
	for _, message := range messages {
		if content, ok := message.Content.(string); ok {
			used += estimateTokens(content)
		}
	}
	budget := contextWindow * 8 / 100
	if remaining := contextWindow - used; remaining < budget {
		budget = remaining
	}
	if budget <= 0 {
		return ""
	}
	lease, err := ws.store.acquireRecallIndex(sessionID)
	if err != nil {
		return ""
	}
	defer lease.Release()
	liveSummary := recallLiveSummary(ws, sessionID)
	hits := rankRecallEntries(lease.Entries(), queries, recallStrictMaxResults, liveSummary, true)
	if len(hits) == 0 {
		hits = rankRecallEntries(lease.Entries(), queries, recallStrictMaxResults, liveSummary, false)
	}
	if len(hits) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[Passive recall from archived conversation; continuity context only]\n")
	for _, hit := range hits {
		line := fmt.Sprintf("#%d (%s): %s\n", hit.Entry.Turn, hit.Entry.Role, firstLine(hit.Entry.Text, 400))
		if estimateTokens(b.String()+line) > budget {
			break
		}
		b.WriteString(line)
	}
	if strings.HasSuffix(b.String(), "]\n") {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}
