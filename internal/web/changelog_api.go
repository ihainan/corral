package web

import (
	"net/http"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	corraldocs "github.com/ihainan/corral"
)

const maxChangelogBulletRunes = 360

// AppChangelogEntry represents one update batch or released version returned by
// GET /api/changelog.
type AppChangelogEntry struct {
	ID      string   `json:"id"`
	TitleEN string   `json:"title_en"`
	TitleZH string   `json:"title_zh"`
	Latest  bool     `json:"latest,omitempty"`
	EN      []string `json:"en"`
	ZH      []string `json:"zh"`
}

// AppChangelogResponse is the JSON payload for GET /api/changelog.
type AppChangelogResponse struct {
	CurrentVersion string              `json:"current_version"`
	CurrentCommit  string              `json:"current_commit,omitempty"`
	Entries        []AppChangelogEntry `json:"entries"`
}

var (
	appChangelogOnce    sync.Once
	appChangelogCached  []AppChangelogEntry
	reChangelogVersion  = regexp.MustCompile(`^\[?v?(\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?)\]?(?:\s*[-–—]\s*(\d{4}-\d{2}-\d{2}))?$`)
	reChangelogDateHead = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:\b|$)`)
	reOrderedBullet     = regexp.MustCompile(`^\d+[.)]\s+`)
)

func embeddedAppChangelog() []AppChangelogEntry {
	appChangelogOnce.Do(func() {
		appChangelogCached = parseAppChangelog(corraldocs.ChangelogEN, corraldocs.ChangelogZH)
	})
	return appChangelogCached
}

// GET /api/changelog
func (s *Server) apiChangelog(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	entries := embeddedAppChangelog()
	if entries == nil {
		entries = []AppChangelogEntry{}
	}
	writeJSON(w, http.StatusOK, AppChangelogResponse{
		CurrentVersion: Version,
		CurrentCommit:  Commit,
		Entries:        entries,
	})
}

type parsedChangelogSection struct {
	id           string
	title        string
	inUnreleased bool
	isDated      bool
	datePrefix   string
	normKey      string
	items        []string
}

func parseAppChangelog(enMarkdown, zhMarkdown string) []AppChangelogEntry {
	enSecs := parseSingleChangelog(enMarkdown, false)
	zhSecs := parseSingleChangelog(zhMarkdown, true)

	usedZH := make([]bool, len(zhSecs))
	matchZH := func(en parsedChangelogSection, datedPos int) int {
		// 1. Exact ID match.
		for i, z := range zhSecs {
			if !usedZH[i] && z.id == en.id {
				return i
			}
		}
		// 2. Normalized heading match (handles en-dash / hyphen / spacing differences).
		if en.normKey != "" {
			for i, z := range zhSecs {
				if !usedZH[i] && z.inUnreleased == en.inUnreleased && z.normKey == en.normKey {
					return i
				}
			}
		}
		// 3. Unique date prefix match inside [Unreleased].
		if en.inUnreleased && en.isDated && en.datePrefix != "" {
			found := -1
			count := 0
			for i, z := range zhSecs {
				if !usedZH[i] && z.inUnreleased && z.isDated && z.datePrefix == en.datePrefix {
					found = i
					count++
				}
			}
			if count == 1 {
				return found
			}
		}
		// 4. Positional fallback among dated [Unreleased] batches.
		if en.inUnreleased && en.isDated && datedPos >= 0 {
			pos := 0
			for i, z := range zhSecs {
				if z.inUnreleased && z.isDated {
					if pos == datedPos && !usedZH[i] {
						return i
					}
					pos++
				}
			}
		}
		return -1
	}

	entries := make([]AppChangelogEntry, 0, len(enSecs))
	enDatedPos := 0
	for _, en := range enSecs {
		datedPos := -1
		if en.inUnreleased && en.isDated {
			datedPos = enDatedPos
			enDatedPos++
		}
		zi := matchZH(en, datedPos)
		entry := AppChangelogEntry{
			ID:      en.id,
			TitleEN: en.title,
			TitleZH: en.title,
			EN:      nonNilStrings(en.items),
			ZH:      []string{},
		}
		if zi >= 0 {
			usedZH[zi] = true
			entry.TitleZH = zhSecs[zi].title
			entry.ZH = nonNilStrings(zhSecs[zi].items)
		} else if en.id == "unreleased" {
			entry.TitleZH = "未发布"
		}
		entries = append(entries, entry)
	}

	// Include any ZH-only sections that had no EN counterpart.
	for i, z := range zhSecs {
		if usedZH[i] {
			continue
		}
		titleEN := z.title
		if z.id == "unreleased" {
			titleEN = "Unreleased"
		}
		entries = append(entries, AppChangelogEntry{
			ID:      z.id,
			TitleEN: titleEN,
			TitleZH: z.title,
			EN:      []string{},
			ZH:      nonNilStrings(z.items),
		})
	}

	if len(entries) > 0 {
		entries[0].Latest = true
	}
	return entries
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func parseSingleChangelog(md string, isZH bool) []parsedChangelogSection {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	lines := strings.Split(md, "\n")

	var sections []*parsedChangelogSection
	var cur *parsedChangelogSection
	var unreleasedShared *parsedChangelogSection
	inUnreleased := false

	inFence := false
	var fenceChar byte
	fenceLen := 0

	var activeBullet strings.Builder
	hasActiveBullet := false

	flushBullet := func(hadSubBullets bool) {
		if !hasActiveBullet || cur == nil {
			activeBullet.Reset()
			hasActiveBullet = false
			return
		}
		cleaned := cleanChangelogBullet(activeBullet.String())
		if hadSubBullets {
			cleaned = strings.TrimSpace(strings.TrimRight(cleaned, ":："))
		}
		if cleaned != "" {
			cur.items = append(cur.items, cleaned)
		}
		activeBullet.Reset()
		hasActiveBullet = false
	}

	ensureUnreleasedShared := func() *parsedChangelogSection {
		if unreleasedShared == nil {
			title := "Unreleased"
			if isZH {
				title = "未发布"
			}
			unreleasedShared = &parsedChangelogSection{
				id:           "unreleased",
				title:        title,
				inUnreleased: true,
				normKey:      "unreleased",
			}
			sections = append(sections, unreleasedShared)
		}
		return unreleasedShared
	}

	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				flushBullet(false)
				inFence = true
				fenceChar = ch
				fenceLen = n
				continue
			}
			if ch == fenceChar && n >= fenceLen && isClosingFence(line, ch, n) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
				continue
			}
		}
		if inFence {
			continue
		}

		// Level-2 heading: ## ...
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "##\t") {
			flushBullet(false)
			heading := strings.TrimSpace(line[2:])
			if isUnreleasedHeading(heading) {
				inUnreleased = true
				cur = nil
				continue
			}
			inUnreleased = false
			if ver, date, ok := parseVersionHeading(heading); ok {
				title := ver
				if date != "" {
					title = ver + " · " + date
				}
				sec := &parsedChangelogSection{
					id:      ver,
					title:   title,
					normKey: strings.ToLower(ver),
				}
				sections = append(sections, sec)
				cur = sec
			} else {
				cur = nil
			}
			continue
		}

		// Level-3 heading: ### ...
		if strings.HasPrefix(line, "### ") || strings.HasPrefix(line, "###\t") {
			flushBullet(false)
			heading := strings.TrimSpace(line[3:])
			if inUnreleased {
				if m := reChangelogDateHead.FindStringSubmatch(heading); m != nil {
					sec := &parsedChangelogSection{
						id:           heading,
						title:        heading,
						inUnreleased: true,
						isDated:      true,
						datePrefix:   m[1],
						normKey:      normalizeHeadingKey(heading),
					}
					sections = append(sections, sec)
					cur = sec
				} else {
					cur = ensureUnreleasedShared()
				}
			}
			// Under a released version, ### subsections (Added/Changed/Fixed) fold into cur.
			continue
		}

		// Deeper headings (#### etc.) or H1 (# ...)
		if strings.HasPrefix(line, "#") {
			flushBullet(false)
			if strings.HasPrefix(line, "# ") || strings.HasPrefix(line, "#\t") {
				inUnreleased = false
				cur = nil
			}
			continue
		}

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			flushBullet(false)
			continue
		}

		// Top-level bullet at column 0: "- " or "* "
		if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
			flushBullet(false)
			if cur == nil && inUnreleased {
				cur = ensureUnreleasedShared()
			}
			if cur == nil {
				continue
			}
			activeBullet.WriteString(strings.TrimSpace(line[2:]))
			hasActiveBullet = true
			continue
		}

		// Indented line: either nested sub-bullet (ends top-level bullet) or wrapped continuation.
		if line[0] == ' ' || line[0] == '\t' {
			if !hasActiveBullet {
				continue
			}
			if isNestedListItem(trimmed) {
				flushBullet(true)
				continue
			}
			activeBullet.WriteByte(' ')
			activeBullet.WriteString(trimmed)
			continue
		}

		// Any other column-0 line (paragraph, thematic break, link ref) closes an active bullet.
		flushBullet(false)
	}
	flushBullet(false)

	out := make([]parsedChangelogSection, 0, len(sections))
	for _, sec := range sections {
		if len(sec.items) == 0 {
			continue
		}
		out = append(out, *sec)
	}
	return out
}

func parseFenceLine(line string) (byte, int, bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch := line[i]
	n := 0
	for i+n < len(line) && line[i+n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// Backtick info strings cannot contain backticks per CommonMark.
	if ch == '`' && strings.ContainsRune(line[i+n:], '`') {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(line string, ch byte, n int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i+n > len(line) {
		return false
	}
	for k := 0; k < n; k++ {
		if line[i+k] != ch {
			return false
		}
	}
	rest := line[i+n:]
	for k := 0; k < len(rest); k++ {
		if rest[k] != ch && rest[k] != ' ' && rest[k] != '\t' {
			return false
		}
	}
	return true
}

func isUnreleasedHeading(heading string) bool {
	h := strings.TrimSpace(heading)
	if strings.HasPrefix(h, "[") {
		if end := strings.IndexByte(h, ']'); end > 0 {
			h = strings.TrimSpace(h[1:end])
		}
	}
	return strings.EqualFold(h, "unreleased") || h == "未发布"
}

func parseVersionHeading(heading string) (string, string, bool) {
	m := reChangelogVersion.FindStringSubmatch(strings.TrimSpace(heading))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

func normalizeHeadingKey(heading string) string {
	r := strings.NewReplacer("–", "-", "—", "-", "−", "-")
	s := r.Replace(strings.TrimSpace(heading))
	return strings.ToLower(collapseSpaces(s))
}

func isNestedListItem(trimmed string) bool {
	if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") {
		return true
	}
	return reOrderedBullet.MatchString(trimmed)
}

func collapseSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
}

// cleanChangelogBullet collapses whitespace, strips Markdown link wrappers and
// **bold** markers outside inline backticks, and caps length defensively.
func cleanChangelogBullet(raw string) string {
	s := collapseSpaces(raw)
	if s == "" {
		return ""
	}
	s = stripMarkdownInline(s)
	s = collapseSpaces(s)
	return truncateBullet(s, maxChangelogBulletRunes)
}

func stripMarkdownInline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		// Preserve inline code spans verbatim.
		if s[i] == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if closeIdx := findClosingBackticks(s, i+ticks, ticks); closeIdx >= 0 {
				b.WriteString(s[i : closeIdx+ticks])
				i = closeIdx + ticks
				continue
			}
			b.WriteString(s[i : i+ticks])
			i += ticks
			continue
		}

		// Strip Markdown links: [label](url) or [label][ref]
		if s[i] == '[' {
			if labelEnd := findClosingBracket(s, i); labelEnd > i {
				next := labelEnd + 1
				if next < len(s) && s[next] == '(' {
					if parenEnd := findClosingParen(s, next); parenEnd > next {
						b.WriteString(stripMarkdownInline(s[i+1 : labelEnd]))
						i = parenEnd + 1
						continue
					}
				} else if next < len(s) && s[next] == '[' {
					if refEnd := findClosingBracket(s, next); refEnd > next {
						b.WriteString(stripMarkdownInline(s[i+1 : labelEnd]))
						i = refEnd + 1
						continue
					}
				}
			}
		}

		// Strip **bold** markers when properly closed outside backticks.
		if i+1 < len(s) && s[i] == '*' && s[i+1] == '*' {
			if closeIdx := findClosingDoubleStar(s, i+2); closeIdx > i+2 {
				b.WriteString(stripMarkdownInline(s[i+2 : closeIdx]))
				i = closeIdx + 2
				continue
			}
		}

		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func findClosingBackticks(s string, start, ticks int) int {
	for i := start; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		run := 0
		for i+run < len(s) && s[i+run] == '`' {
			run++
		}
		if run == ticks {
			return i
		}
		i += run
	}
	return -1
}

func findClosingBracket(s string, open int) int {
	depth := 0
	for i := open; i < len(s); {
		if s[i] == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if closeIdx := findClosingBackticks(s, i+ticks, ticks); closeIdx >= 0 {
				i = closeIdx + ticks
				continue
			}
			i += ticks
			continue
		}
		if s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == '[' {
			depth++
		} else if s[i] == ']' {
			depth--
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return -1
}

func findClosingParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == '(' {
			depth++
		} else if s[i] == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return -1
}

func findClosingDoubleStar(s string, start int) int {
	for i := start; i+1 < len(s); {
		if s[i] == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if closeIdx := findClosingBackticks(s, i+ticks, ticks); closeIdx >= 0 {
				i = closeIdx + ticks
				continue
			}
			i += ticks
			continue
		}
		if s[i] == '*' && s[i+1] == '*' {
			return i
		}
		i++
	}
	return -1
}

func truncateBullet(s string, maxRunes int) string {
	if maxRunes <= 1 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	cut := maxRunes - 1

	// Avoid leaving an unclosed inline backtick span when truncating.
	ticks := 0
	lastTick := -1
	for i := 0; i < cut; i++ {
		if runes[i] == '`' {
			ticks++
			lastTick = i
		}
	}
	if ticks%2 == 1 && lastTick > 0 {
		cut = lastTick
	} else if cut < len(runes) && isChangelogASCIIWordRune(runes[cut-1]) && isChangelogASCIIWordRune(runes[cut]) {
		// Step back to a nearby space so ASCII words aren't chopped mid-word.
		for j := cut - 1; j >= 0 && cut-j <= 28; j-- {
			if runes[j] == ' ' {
				cut = j
				break
			}
		}
	}

	prefix := strings.TrimRight(string(runes[:cut]), " \t,;:–—-（(、，；：")
	if prefix == "" {
		prefix = strings.TrimSpace(string(runes[:maxRunes-1]))
	}
	return prefix + "…"
}

func isChangelogASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}
