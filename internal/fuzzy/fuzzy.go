package fuzzy

import (
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Result holds the outcome of a fuzzy match against a single string or multi-field record.
type Result struct {
	Score     int
	Positions []int // rune indices matched in the primary string
	Matched   bool
}

func containsWhitespace(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\r', '\v', '\f':
			return true
		}
		if s[i] >= 0x80 {
			for _, r := range s {
				if unicode.IsSpace(r) {
					return true
				}
			}
			return false
		}
	}
	return false
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func asciiLower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// Match performs an fzf-style optimal fuzzy match of query against target.
// Multi-word queries (whitespace separated) require every token to match (AND semantics).
// Higher scores represent stronger matches: exact > prefix > word/CamelCase boundary > contiguous > scattered.
func Match(query, target string) Result {
	qTrim := strings.TrimSpace(query)
	if qTrim == "" {
		return Result{Score: 0, Matched: true}
	}
	if !containsWhitespace(qTrim) {
		return matchToken(qTrim, target)
	}
	tokens := strings.Fields(qTrim)
	if len(tokens) == 1 {
		return matchToken(tokens[0], target)
	}
	totalScore := 0
	posSet := make(map[int]bool)
	for _, tok := range tokens {
		res := matchToken(tok, target)
		if !res.Matched {
			return Result{}
		}
		totalScore += res.Score
		for _, p := range res.Positions {
			posSet[p] = true
		}
	}
	positions := make([]int, 0, len(posSet))
	for p := range posSet {
		positions = append(positions, p)
	}
	sort.Ints(positions)
	return Result{Score: totalScore, Positions: positions, Matched: true}
}

// MatchPath performs a path-aware fuzzy match that boosts basename matches over parent directory matches.
// The path has slashes; what is typed may have the separators of the system.
func MatchPath(query, filePath string) Result {
	query = filepath.ToSlash(query)
	fullRes := Match(query, filePath)
	slashIdx := strings.LastIndexByte(filePath, '/')
	if slashIdx < 0 {
		return fullRes
	}
	base := filePath[slashIdx+1:]
	if base == "" {
		return fullRes
	}
	baseRes := Match(query, base)
	if baseRes.Matched {
		// Shift basename positions into full path rune coordinates and add a strong basename bonus
		prefixRunes := utf8.RuneCountInString(filePath[:slashIdx+1])
		for i := range baseRes.Positions {
			baseRes.Positions[i] += prefixRunes
		}
		baseRes.Score += 2500
		if !fullRes.Matched || baseRes.Score >= fullRes.Score {
			return baseRes
		}
	}
	return fullRes
}

// ScoreFields scores a candidate with primary (name/command/filename), secondary (description/detail),
// and category fields.
//
// Tier hierarchy guarantees primary matches ALWAYS outrank secondary/description matches,
// and prevents noisy mid-word false positives in descriptions (e.g. "ze" matching "Organize"):
//   - Tier 1 (30000+): All query tokens match primary
//   - Tier 2 (15000+): Multi-word query matches across primary + category (e.g. "view zen")
//   - Tier 3 (4000+):  Query matches a word prefix in secondary description (e.g. "org" -> "Organize")
//   - Tier 4 (1000+):  Query (>=3 chars) appears as contiguous substring in secondary or combined fields
func ScoreFields(query, primary, secondary, category string) Result {
	qTrim := strings.TrimSpace(query)
	if qTrim == "" {
		return Result{Score: 0, Matched: true}
	}

	// 1. Primary field match (command name, symbol name, filename, setting label)
	primRes := scorePrimary(qTrim, primary)
	if primRes.Matched {
		return Result{
			Score:     30000 + primRes.Score,
			Positions: primRes.Positions,
			Matched:   true,
		}
	}

	// 2. Multi-token query matching across primary + category (e.g., "go fmt", "panel max")
	var singleBuf [1]string
	var tokens []string
	if !containsWhitespace(qTrim) {
		singleBuf[0] = qTrim
		tokens = singleBuf[:]
	} else {
		tokens = strings.Fields(qTrim)
	}
	if len(tokens) > 1 {
		allHit := true
		sum := 0
		posSet := make(map[int]bool)
		for _, tok := range tokens {
			if pr := scorePrimary(tok, primary); pr.Matched {
				sum += pr.Score + 500
				for _, p := range pr.Positions {
					posSet[p] = true
				}
			} else if cr := matchToken(tok, category); cr.Matched && isWordPrefixSubstring(tok, category) {
				sum += cr.Score
			} else if wordScore, ok := matchSecondaryWordPrefix(tok, secondary); ok {
				sum += wordScore
			} else {
				allHit = false
				break
			}
		}
		if allHit {
			positions := make([]int, 0, len(posSet))
			for p := range posSet {
				positions = append(positions, p)
			}
			sort.Ints(positions)
			return Result{Score: 15000 + sum, Positions: positions, Matched: true}
		}
	}

	// 3. Category exact/prefix match (e.g. typing "git", "panel", "debug")
	if category != "" && isWordPrefixSubstring(qTrim, category) {
		if cr := matchToken(qTrim, category); cr.Matched {
			return Result{Score: 8000 + cr.Score, Matched: true}
		}
	}

	// 4. Secondary description match: require word-prefix match for short queries (<3 chars)
	// so "ze" NEVER pulls in "Organize" / "Maximize" / "size"!
	if secondary != "" {
		allWordsPrefix := true
		secScore := 0
		for _, tok := range tokens {
			if ws, ok := matchSecondaryWordPrefix(tok, secondary); ok {
				secScore += ws
			} else {
				allWordsPrefix = false
				break
			}
		}
		if allWordsPrefix {
			return Result{Score: 4000 + secScore, Matched: true}
		}

		// For longer queries (>= 3 chars per token), allow contiguous substring match in secondary
		if allTokensMinLen(tokens, 3) {
			lowSec := strings.ToLower(secondary)
			allSub := true
			subScore := 0
			for _, tok := range tokens {
				lt := strings.ToLower(tok)
				idx := strings.Index(lowSec, lt)
				if idx < 0 {
					allSub = false
					break
				}
				subScore += 500 - minInt(idx*2, 300) + len(lt)*20
			}
			if allSub {
				return Result{Score: 1000 + subScore, Matched: true}
			}
		}
	}

	return Result{}
}

// scorePrimary handles both path-like primaries ("go/calculator.go") and command-like primaries ("font <px>").
func scorePrimary(query, primary string) Result {
	if strings.Contains(primary, "/") {
		return MatchPath(query, primary)
	}
	res := Match(query, primary)
	// For command labels with argument placeholders like "font <px>" or "max [panel]",
	// also check the command head before the first space so typing "font" gets exact-match credit!
	if sp := strings.IndexByte(primary, ' '); sp > 0 {
		head := primary[:sp]
		headRes := Match(query, head)
		if headRes.Matched {
			headRes.Score += 400 // slight bonus for matching the command verb itself
			if !res.Matched || headRes.Score > res.Score {
				return headRes
			}
		}
	}
	return res
}

func isASCIIWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isASCIIWordBoundary(s string, i int) bool {
	if i == 0 {
		return true
	}
	prev := s[i-1]
	cur := s[i]
	if !isASCIIWordChar(prev) && isASCIIWordChar(cur) {
		return true
	}
	if cur >= 'A' && cur <= 'Z' && prev >= 'a' && prev <= 'z' {
		return true
	}
	return false
}

// matchSecondaryWordPrefix checks if token is a prefix of any word (or CamelCase word) in text.
func matchSecondaryWordPrefix(tok, text string) (int, bool) {
	if len(tok) == 0 || len(text) == 0 {
		return 0, false
	}
	if isASCIIString(tok) && isASCIIString(text) {
		m := len(tok)
		n := len(text)
		if m > n {
			return 0, false
		}
		for i := 0; i <= n-m; i++ {
			if !isASCIIWordBoundary(text, i) {
				continue
			}
			ok := true
			for j := 0; j < m; j++ {
				if asciiLower(text[i+j]) != asciiLower(tok[j]) {
					ok = false
					break
				}
			}
			if ok {
				wordEnd := i+m == n || !isASCIIWordChar(text[i+m])
				bonus := 400 - minInt(i*3, 250) + m*40
				if wordEnd {
					bonus += 300
				}
				return bonus, true
			}
		}
		return 0, false
	}

	qRunes := []rune(strings.ToLower(tok))
	if len(qRunes) == 0 {
		return 0, false
	}
	tRunes := []rune(text)
	tLower := []rune(strings.ToLower(text))
	n := len(tRunes)
	m := len(qRunes)
	if m > n {
		return 0, false
	}
	for i := 0; i <= n-m; i++ {
		if !isWordBoundary(tRunes, i) {
			continue
		}
		ok := true
		for j := 0; j < m; j++ {
			if tLower[i+j] != qRunes[j] {
				ok = false
				break
			}
		}
		if ok {
			// Exact full word match gets an extra boost
			wordEnd := i+m == n || !isWordChar(tRunes[i+m])
			bonus := 400 - minInt(i*3, 250) + m*40
			if wordEnd {
				bonus += 300
			}
			return bonus, true
		}
	}
	return 0, false
}

func isWordPrefixSubstring(tok, text string) bool {
	_, ok := matchSecondaryWordPrefix(tok, text)
	return ok
}

func allTokensMinLen(tokens []string, minLen int) bool {
	for _, t := range tokens {
		if len([]rune(t)) < minLen {
			return false
		}
	}
	return len(tokens) > 0
}

// matchToken uses optimal dynamic programming to find the highest-scoring subsequence alignment
// of a single query token inside target.
func matchToken(tok, target string) Result {
	if len(tok) == 0 {
		return Result{Score: 0, Matched: true}
	}
	ascii := isASCIIString(tok) && isASCIIString(target)
	if ascii {
		m := len(tok)
		n := len(target)
		if m > n {
			return Result{}
		}
		// Zero-alloc O(n) subsequence feasibility check before allocating any DP memory
		qi := 0
		qb := asciiLower(tok[0])
		for ti := 0; ti < n; ti++ {
			if asciiLower(target[ti]) == qb {
				qi++
				if qi == m {
					break
				}
				qb = asciiLower(tok[qi])
			}
		}
		if qi < m {
			return Result{}
		}
	}

	var qOrig, tOrig, qLow, tLow []rune
	var m, n int
	if ascii {
		m = len(tok)
		n = len(target)
	} else {
		qOrig = []rune(tok)
		tOrig = []rune(target)
		m = len(qOrig)
		n = len(tOrig)
		if m > n {
			return Result{}
		}
		qLow = make([]rune, m)
		for i, r := range qOrig {
			qLow[i] = unicode.ToLower(r)
		}
		tLow = make([]rune, n)
		for i, r := range tOrig {
			tLow[i] = unicode.ToLower(r)
		}
		qi := 0
		for ti := 0; ti < n && qi < m; ti++ {
			if tLow[ti] == qLow[qi] {
				qi++
			}
		}
		if qi < m {
			return Result{}
		}
	}

	// Flatten DP tables + bonus into a single contiguous slice (or stack buffer for typical inputs)
	const negInf = -1 << 28
	stride := m * n
	needed := n + 3*stride
	var stackMem [1024]int
	var mem []int
	if needed <= len(stackMem) {
		mem = stackMem[:needed]
	} else {
		mem = make([]int, needed)
	}
	bonus := mem[:n]
	dp := mem[n : n+stride]
	streak := mem[n+stride : n+2*stride]
	prev := mem[n+2*stride : n+3*stride]

	if ascii {
		lastSlash := -1
		for i := 0; i < n; i++ {
			if target[i] == '/' || target[i] == '\\' {
				lastSlash = i
			}
		}
		for i := 0; i < n; i++ {
			b := target[i]
			if i == 0 {
				bonus[i] = 300
			} else if i == lastSlash+1 && lastSlash >= 0 {
				bonus[i] = 280
			} else if isSep(rune(target[i-1])) && !isSep(rune(b)) {
				bonus[i] = 220
			} else if b >= 'A' && b <= 'Z' && ((target[i-1] >= 'a' && target[i-1] <= 'z') || (i+1 < n && target[i+1] >= 'a' && target[i+1] <= 'z')) {
				bonus[i] = 200
			} else {
				bonus[i] = 0
			}
		}
	} else {
		lastSlash := -1
		for i, r := range tOrig {
			if r == '/' || r == '\\' {
				lastSlash = i
			}
		}
		for i := 0; i < n; i++ {
			if i == 0 {
				bonus[i] = 300
			} else if i == lastSlash+1 && lastSlash >= 0 {
				bonus[i] = 280
			} else if isSep(tOrig[i-1]) && !isSep(tOrig[i]) {
				bonus[i] = 220
			} else if unicode.IsUpper(tOrig[i]) && (unicode.IsLower(tOrig[i-1]) || (i+1 < n && unicode.IsLower(tOrig[i+1]))) {
				bonus[i] = 200
			} else {
				bonus[i] = 0
			}
		}
	}

	for idx := 0; idx < stride; idx++ {
		dp[idx] = negInf
		streak[idx] = 0
		prev[idx] = -1
	}

	// Base row i = 0
	for j := 0; j < n; j++ {
		var eq, exactCase bool
		if ascii {
			eq = asciiLower(target[j]) == asciiLower(tok[0])
			exactCase = target[j] == tok[0]
		} else {
			eq = tLow[j] == qLow[0]
			exactCase = tOrig[j] == qOrig[0]
		}
		if eq {
			s := 100 + bonus[j] - minInt(j*4, 120)
			if exactCase {
				s += 15
			}
			dp[j] = s
			streak[j] = 1
		}
	}

	// Transitions i = 1..m-1
	for i := 1; i < m; i++ {
		bestGapVal := negInf
		bestGapK := -1
		prevRow := (i - 1) * n
		curRow := i * n

		for j := i; j < n; j++ {
			if k := j - 2; k >= i-1 && dp[prevRow+k] > negInf/2 {
				cand := dp[prevRow+k] + 4*k
				if cand > bestGapVal {
					bestGapVal = cand
					bestGapK = k
				}
			}
			var eq, exactCase bool
			if ascii {
				eq = asciiLower(target[j]) == asciiLower(tok[i])
				exactCase = target[j] == tok[i]
			} else {
				eq = tLow[j] == qLow[i]
				exactCase = tOrig[j] == qOrig[i]
			}
			if !eq {
				continue
			}

			charScore := 100 + bonus[j]
			if exactCase {
				charScore += 15
			}

			best := negInf
			bestK := -1
			bestSt := 1

			// Option A: Consecutive match from j-1
			if dp[prevRow+j-1] > negInf/2 {
				st := streak[prevRow+j-1] + 1
				consecBonus := 120 + minInt(st*30, 240)
				cand := dp[prevRow+j-1] + charScore + consecBonus
				if cand > best {
					best = cand
					bestK = j - 1
					bestSt = st
				}
			}

			// Option B: Match with gap from best k <= j-2
			if bestGapK >= 0 {
				gap := j - bestGapK - 1
				gapPen := 12 + (gap-1)*4
				cand := dp[prevRow+bestGapK] + charScore - gapPen
				if cand > best {
					best = cand
					bestK = bestGapK
					bestSt = 1
				}
			}

			if best > negInf/2 {
				dp[curRow+j] = best
				prev[curRow+j] = bestK
				streak[curRow+j] = bestSt
			}
		}
	}

	// Pick best ending index j for row m-1
	bestScore := negInf
	bestEnd := -1
	lastRow := (m - 1) * n
	for j := m - 1; j < n; j++ {
		if dp[lastRow+j] > bestScore {
			bestScore = dp[lastRow+j]
			bestEnd = j
		}
	}
	if bestEnd < 0 || bestScore <= negInf/2 {
		return Result{}
	}

	// Reconstruct matched rune positions
	positions := make([]int, m)
	cur := bestEnd
	for i := m - 1; i >= 0; i-- {
		positions[i] = cur
		cur = prev[i*n+cur]
	}

	// Global match quality bonuses: exact > prefix > boundary-contiguous > CamelCase/word acronym > mid-word contiguous
	exactPrefix := true
	if ascii {
		for i := 0; i < m; i++ {
			if asciiLower(target[i]) != asciiLower(tok[i]) {
				exactPrefix = false
				break
			}
		}
	} else {
		for i := 0; i < m; i++ {
			if tLow[i] != qLow[i] {
				exactPrefix = false
				break
			}
		}
	}
	allBoundary := m >= 2
	for _, p := range positions {
		if bonus[p] < 200 {
			allBoundary = false
			break
		}
	}
	if exactPrefix && m == n {
		bestScore += 10000
	} else if exactPrefix {
		bestScore += 6000
	} else if positions[m-1]-positions[0]+1 == m {
		bestScore += 1200
		if positions[0] > 0 && bonus[positions[0]] >= 200 {
			bestScore += 1500
		}
	} else if allBoundary {
		if positions[0] == 0 || bonus[positions[0]] >= 280 {
			bestScore += 2500
		} else {
			bestScore += 1800
		}
	}

	bestScore -= minInt(n-m, 200)

	return Result{
		Score:     bestScore,
		Positions: positions,
		Matched:   true,
	}
}

// HighlightMatches wraps matched rune positions inside text with matchANSI and restores baseANSI.
// If positions is empty, returns baseANSI + text + "\x1b[0m".
func HighlightMatches(text string, positions []int, baseANSI, matchANSI string) string {
	if len(positions) == 0 {
		return baseANSI + text + "\x1b[0m"
	}
	posSet := make(map[int]bool, len(positions))
	for _, p := range positions {
		posSet[p] = true
	}
	var b strings.Builder
	inMatch := false
	b.WriteString(baseANSI)
	for i, r := range []rune(text) {
		wantMatch := posSet[i]
		if wantMatch && !inMatch {
			b.WriteString(matchANSI)
			inMatch = true
		} else if !wantMatch && inMatch {
			b.WriteString("\x1b[0m")
			b.WriteString(baseANSI)
			inMatch = false
		}
		b.WriteRune(r)
	}
	b.WriteString("\x1b[0m")
	return b.String()
}

func isSep(r rune) bool {
	return r == '/' || r == '\\' || r == '.' || r == '_' || r == '-' || r == ' ' || r == ':' || r == '(' || r == '['
}

func isWordChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isWordBoundary(runes []rune, i int) bool {
	if i == 0 {
		return true
	}
	if !isWordChar(runes[i-1]) && isWordChar(runes[i]) {
		return true
	}
	if unicode.IsUpper(runes[i]) && unicode.IsLower(runes[i-1]) {
		return true
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
