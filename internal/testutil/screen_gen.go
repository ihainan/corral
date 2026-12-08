package testutil

import (
	"encoding/json"
	"fmt"
	"strings"
)

// GeneratedFixture holds the deterministic output of one generated variant.
type GeneratedFixture struct {
	Name     string
	Text     string
	JSONData []byte
	Expect   ScreenExpect
}

type borderStyle string

const (
	borderNone     borderStyle = "none"
	borderPure     borderStyle = "pure"
	borderThick    borderStyle = "thick"
	borderTitledZh borderStyle = "titled-zh"
	borderTitledEn borderStyle = "titled-en"
)

var allWidths = []int{40, 60, 80, 120}
var allBorders = []borderStyle{borderNone, borderPure, borderThick, borderTitledZh, borderTitledEn}

// runeDisplayWidth returns terminal column width (2 for CJK/full-width, 1 otherwise).
func runeDisplayWidth(r rune) int {
	if (r >= 0x1100 && r <= 0x115f) ||
		(r >= 0x2e80 && r <= 0x303e) ||
		(r >= 0x3041 && r <= 0x33ff) ||
		(r >= 0x3400 && r <= 0x4dbf) ||
		(r >= 0x4e00 && r <= 0x9fff) ||
		(r >= 0xa000 && r <= 0xa4cf) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe30 && r <= 0xfe4f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x20000 && r <= 0x3fffd) {
		return 2
	}
	return 1
}

func stringDisplayWidth(s string) int {
	w := 0
	for _, r := range s {
		w += runeDisplayWidth(r)
	}
	return w
}

func isCJKWidthRune(r rune) bool {
	return (r >= 0x3000 && r <= 0x9fff) || (r >= 0xff00 && r <= 0xffef)
}

// wrapToWidth wraps text to terminal column width maxCols (Chinese/wide = 2 cols),
// prefixing line 0 with firstPrefix and continuation lines with contPrefix.
// It preserves exact round-trip joinability under askScreen/prompt_semantic's
// CJK-aware joinWrapped rule (no space inserted when either side is CJK; space
// inserted when both sides are non-CJK).
func wrapToWidth(text, firstPrefix, contPrefix string, maxCols int) []string {
	runes := []rune(text)
	if len(runes) == 0 {
		return nil
	}
	var lines []string
	prefix := firstPrefix
	pos := 0
	for pos < len(runes) {
		budget := maxCols - stringDisplayWidth(prefix)
		if budget < 12 {
			budget = 12
		}
		// Advance as far as budget allows.
		col := 0
		end := pos
		for end < len(runes) {
			rw := runeDisplayWidth(runes[end])
			if col+rw > budget && end > pos {
				break
			}
			col += rw
			end++
		}
		if end >= len(runes) {
			lines = append(lines, prefix+strings.TrimSpace(string(runes[pos:])))
			break
		}
		// Find the best valid break point <= end.
		// Valid breaks:
		//  1. At a space between two non-CJK runes (space is consumed; joinWrapped restores ' ').
		//  2. Between two runes where at least one is CJK and neither is a space (joinWrapped joins without space).
		breakAt := -1
		consumeSpace := false
		for i := end; i > pos; i-- {
			if i < len(runes) && runes[i] == ' ' {
				prev := runes[i-1]
				if i+1 < len(runes) && !isCJKWidthRune(prev) && !isCJKWidthRune(runes[i+1]) {
					breakAt = i
					consumeSpace = true
					break
				}
			}
			if i < len(runes) && runes[i-1] != ' ' && runes[i] != ' ' && (isCJKWidthRune(runes[i-1]) || isCJKWidthRune(runes[i])) {
				breakAt = i
				consumeSpace = false
				break
			}
		}
		if breakAt <= pos {
			// Fallback: scan forward to the next valid break point rather than corrupting joinWrapped.
			for i := end; i < len(runes); i++ {
				if runes[i] == ' ' && i > pos && i+1 < len(runes) && !isCJKWidthRune(runes[i-1]) && !isCJKWidthRune(runes[i+1]) {
					breakAt = i
					consumeSpace = true
					break
				}
				if i > pos && runes[i-1] != ' ' && runes[i] != ' ' && (isCJKWidthRune(runes[i-1]) || isCJKWidthRune(runes[i])) {
					breakAt = i
					consumeSpace = false
					break
				}
			}
		}
		if breakAt <= pos {
			lines = append(lines, prefix+string(runes[pos:]))
			break
		}
		lines = append(lines, prefix+string(runes[pos:breakAt]))
		if consumeSpace {
			pos = breakAt + 1
		} else {
			pos = breakAt
		}
		prefix = contPrefix
	}
	return lines
}

func makeTopRule(width int) string {
	return strings.Repeat("─", width)
}

func makeBottomBorder(style borderStyle, width int) string {
	switch style {
	case borderNone:
		return ""
	case borderPure:
		return strings.Repeat("─", width)
	case borderThick:
		return strings.Repeat("━", width)
	case borderTitledZh:
		title := "ZGCAI 两院内部博客系统"
		// Keep at least 2 leading dashes + space + title + space + 1 trailing dash.
		lead := width - stringDisplayWidth(title) - 3
		if lead < 2 {
			lead = 2
		}
		return strings.Repeat("─", lead) + " " + title + " ─"
	case borderTitledEn:
		title := "my-feature-session"
		lead := width - stringDisplayWidth(title) - 3
		if lead < 2 {
			lead = 2
		}
		return strings.Repeat("─", lead) + " " + title + " ─"
	default:
		return ""
	}
}

func wrapHint(hint string, width int) []string {
	if stringDisplayWidth(hint) <= width {
		return []string{hint}
	}
	// Wrap on " · " boundaries first so hint segments stay readable on narrow widths.
	parts := strings.Split(hint, " · ")
	var out []string
	cur := ""
	for i, p := range parts {
		seg := p
		if i < len(parts)-1 {
			seg += " ·"
		}
		if cur == "" {
			cur = seg
			continue
		}
		cand := cur + " " + seg
		if stringDisplayWidth(cand) <= width {
			cur = cand
		} else {
			out = append(out, cur)
			cur = seg
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

type reviewBase struct {
	id          string
	tabs        []ScreenTab
	tabLine     string
	questions   []string
	shortAns    []string
	multiAns    []string
	includeHint bool
}

type askBase struct {
	id       string
	tabs     []ScreenTab
	tabLine  string
	question string
	options  []ScreenOption
	hint     string
}

func renderReviewVariant(base reviewBase, width int, border borderStyle, multiAns, withBar, withScroll bool) GeneratedFixture {
	return renderReviewVariantWithHint(base, width, border, multiAns, withBar, withScroll, nil, "")
}

func renderReviewVariantWithHint(base reviewBase, width int, border borderStyle, multiAns, withBar, withScroll bool, hintOverride []string, suffix string) GeneratedFixture {
	ansMode := "short"
	answers := base.shortAns
	if multiAns {
		ansMode = "multiline"
		answers = base.multiAns
	}
	barTag := "nobar"
	if withBar {
		barTag = "bar"
	}
	scrollTag := "noscroll"
	if withScroll {
		scrollTag = "scroll"
	}
	name := fmt.Sprintf("%s-w%d-%s-%s-%s-%s%s", base.id, width, border, ansMode, barTag, scrollTag, suffix)

	var lines []string
	lines = append(lines, makeTopRule(width))
	lines = append(lines, base.tabLine)
	lines = append(lines, "")
	lines = append(lines, "Review your answers")
	lines = append(lines, "")

	var qa []ScreenQA
	for i, q := range base.questions {
		qFirst := "  ● "
		qCont := "    "
		if withBar {
			qFirst = "  │ ● "
			qCont = "  │   "
		}
		lines = append(lines, wrapToWidth(q, qFirst, qCont, width)...)

		a := answers[i]
		aFirst := "    → "
		aCont := "    " // Continuation line intentionally has NO "→"
		if withBar && i == 1 {
			aFirst = "  │ → "
			aCont = "  │   "
		}
		// For multiline answers, cap wrap width at 44 cols so even w80/w120 produce
		// a genuine multi-line answer continuation without →.
		ansWidth := width
		if multiAns && ansWidth > 44 {
			ansWidth = 44
		}
		lines = append(lines, wrapToWidth(a, aFirst, aCont, ansWidth)...)
		qa = append(qa, ScreenQA{Question: q, Answer: a})
	}

	if withScroll {
		lines = append(lines, "  ↑ 1 more line")
	} else {
		lines = append(lines, "")
	}
	lines = append(lines, "❯ 1. Submit answers")
	lines = append(lines, "  2. Cancel")
	if len(hintOverride) > 0 {
		lines = append(lines, "")
		lines = append(lines, hintOverride...)
	} else if base.includeHint {
		lines = append(lines, "")
		lines = append(lines, wrapHint("Enter to select · ↑/↓ to navigate · Esc to cancel", width)...)
	}
	if b := makeBottomBorder(border, width); b != "" {
		lines = append(lines, b)
	}

	exp := ScreenExpect{
		Name:          name,
		Description:   fmt.Sprintf("Generated %s variant (width=%d, border=%s, answer=%s, bar=%v, scroll=%v)", base.id, width, border, ansMode, withBar, withScroll),
		Agent:         "claude",
		Kind:          "review",
		Tabs:          base.tabs,
		Answers:       qa,
		Options:       []ScreenOption{{N: 1, Label: "Submit answers", Cursor: true}, {N: 2, Label: "Cancel", Cursor: false}},
		Cursor:        1,
		NotifyKind:    "question",
		GeneratedFrom: base.id,
	}
	jb, _ := json.MarshalIndent(exp, "", "  ")
	jb = append(jb, '\n')
	return GeneratedFixture{
		Name:     name,
		Text:     strings.Join(lines, "\n") + "\n",
		JSONData: jb,
		Expect:   exp,
	}
}

func renderAskVariant(base askBase, width int, border borderStyle, withBar, withScroll bool) GeneratedFixture {
	return renderAskVariantWithHint(base, width, border, withBar, withScroll, nil, "")
}

func renderAskVariantWithHint(base askBase, width int, border borderStyle, withBar, withScroll bool, hintOverride []string, suffix string) GeneratedFixture {
	barTag := "nobar"
	if withBar {
		barTag = "bar"
	}
	scrollTag := "noscroll"
	if withScroll {
		scrollTag = "scroll"
	}
	name := fmt.Sprintf("%s-w%d-%s-%s-%s%s", base.id, width, border, barTag, scrollTag, suffix)

	var lines []string
	lines = append(lines, makeTopRule(width))
	lines = append(lines, base.tabLine)
	lines = append(lines, "")

	qPrefix := ""
	if withBar {
		qPrefix = "│ "
	}
	lines = append(lines, wrapToWidth(base.question, qPrefix, qPrefix, width)...)
	lines = append(lines, "")

	for _, o := range base.options {
		mark := "  "
		if o.Cursor {
			mark = "❯ "
		}
		lines = append(lines, fmt.Sprintf("%s%d. %s", mark, o.N, o.Label))
	}
	lines = append(lines, makeTopRule(width))
	lines = append(lines, "  Chat about this")
	if withScroll {
		lines = append(lines, " ↑ 1 more line")
	} else {
		lines = append(lines, "")
	}
	hintLines := hintOverride
	if len(hintLines) == 0 {
		hintLines = wrapHint(base.hint, width)
	}
	lines = append(lines, hintLines...)
	if b := makeBottomBorder(border, width); b != "" {
		lines = append(lines, b)
	}

	exp := ScreenExpect{
		Name:          name,
		Description:   fmt.Sprintf("Generated %s variant (width=%d, border=%s, bar=%v, scroll=%v)", base.id, width, border, withBar, withScroll),
		Agent:         "claude",
		Kind:          "question",
		Tabs:          base.tabs,
		Question:      base.question,
		Options:       base.options,
		Cursor:        1,
		NotifyKind:    "question",
		GeneratedFrom: base.id,
	}
	jb, _ := json.MarshalIndent(exp, "", "  ")
	jb = append(jb, '\n')
	return GeneratedFixture{
		Name:     name,
		Text:     strings.Join(lines, "\n") + "\n",
		JSONData: jb,
		Expect:   exp,
	}
}

// GenerateScreenVariants produces the deterministic matrix of screen variants
// covering widths 40/60/80/120 (CJK=2 cols), all 5 bottom borders, short vs
// multi-line answers (continuation without →), with/without │ vertical bar,
// and with/without "↑ 1 more line".
func GenerateScreenVariants() []GeneratedFixture {
	revZh := reviewBase{
		id:      "review-zh",
		tabLine: "←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →",
		tabs: []ScreenTab{
			{Label: "讨论功能", Answered: true},
			{Label: "段落讨论", Answered: true},
		},
		questions: []string{
			"讨论的类型标签（疑问、纠错、复现结果、合作意向）和作者的标记已处理功能，要不要删？",
			"段落讨论（选中正文某一段后在侧边讨论）要不要保留？",
		},
		shortAns: []string{
			"保留标签，删除标记已处理",
			"保留（推荐）",
		},
		multiAns: []string{
			"标记已处理并写处理说明的作用是什么，为什么我们要给作者开放这种功能，线上到底有没有真实使用场景。",
			"先保留段落讨论，等灰度观察两周后再看点击数据和反馈情况决定是否继续维护。",
		},
		includeHint: false,
	}
	revEn := reviewBase{
		id:      "review-en",
		tabLine: "←  ☒ Scope  ☒ Deploy  ✔ Submit  →",
		tabs: []ScreenTab{
			{Label: "Scope", Answered: true},
			{Label: "Deploy", Answered: true},
		},
		questions: []string{
			"Which deployment window and backup strategy should we use for tonight's rollout?",
			"Should we keep read-only fallback cache enabled while the primary service restarts?",
		},
		shortAns: []string{
			"Window 1 with full backup",
			"Yes, keep fallback cache",
		},
		multiAns: []string{
			"Use Window 1 with a full database backup and verify rollback on staging before opening production traffic.",
			"Keep the read-only fallback cache enabled with a visible stale-data timestamp during the restart window.",
		},
		includeHint: true,
	}
	askZh := askBase{
		id:      "ask-zh",
		tabLine: "←  ☐ 范围  ☐ 策略  ✔ Submit  →",
		tabs: []ScreenTab{
			{Label: "范围", Answered: false},
			{Label: "策略", Answered: false},
		},
		question: "这次上线前需要先做整库备份并演练恢复流程，还是直接按灰度批次逐步切换流量？",
		options: []ScreenOption{
			{N: 1, Label: "先备份并演练（推荐）", Cursor: true},
			{N: 2, Label: "直接灰度切换", Cursor: false},
			{N: 3, Label: "Type something.", Cursor: false},
		},
		hint: "Enter to select · ↑/↓ to navigate · Esc to cancel",
	}
	askEn := askBase{
		id:      "ask-en",
		tabLine: "←  ☐ Storage  ☐ Cache  ✔ Submit  →",
		tabs: []ScreenTab{
			{Label: "Storage", Answered: false},
			{Label: "Cache", Answered: false},
		},
		question: "Which storage backend should this service use for persistent session snapshots?",
		options: []ScreenOption{
			{N: 1, Label: "SQLite (Recommended)", Cursor: true},
			{N: 2, Label: "PostgreSQL", Cursor: false},
			{N: 3, Label: "Type something.", Cursor: false},
		},
		hint: "Enter to select · ↑/↓ to navigate · Esc to cancel",
	}

	var out []GeneratedFixture
	seen := map[string]bool{}
	add := func(g GeneratedFixture) {
		if !seen[g.Name] {
			seen[g.Name] = true
			out = append(out, g)
		}
	}

	// Review variants (zh & en):
	// 1. All 4 widths x (short, multiline) x (bar, nobar), rotating borders & scroll.
	// 2. All 5 borders at widths 40 and 80 with multiline + bar + scroll.
	for bi, base := range []reviewBase{revZh, revEn} {
		idx := bi
		for _, w := range allWidths {
			for _, multi := range []bool{false, true} {
				for _, bar := range []bool{false, true} {
					b := allBorders[idx%len(allBorders)]
					scroll := (idx % 2) == 1
					add(renderReviewVariant(base, w, b, multi, bar, scroll))
					idx++
				}
			}
		}
		for _, w := range []int{40, 80} {
			for _, b := range allBorders {
				add(renderReviewVariant(base, w, b, true, true, true))
			}
		}
	}

	// AskUserQuestion variants (zh & en):
	// All 4 widths x all 5 bottom borders, alternating bar/nobar and scroll/noscroll.
	for bi, base := range []askBase{askZh, askEn} {
		idx := bi
		for _, w := range allWidths {
			for _, b := range allBorders {
				bar := (idx % 2) == 0
				scroll := ((idx / 2) % 2) == 1
				add(renderAskVariant(base, w, b, bar, scroll))
				idx++
			}
		}
	}

	// Narrow-pane 3-line wrapped key-hint variants across Review and AskUserQuestion
	// (covering mid-segment wrapping across 3 lines with and without bottom borders).
	hint3Lines := []string{
		"Enter to select · Tab/Arrow keys to",
		"navigate · Tab to switch",
		"questions · Esc to cancel",
	}
	hint3Borders := []borderStyle{borderNone, borderPure, borderTitledZh, borderTitledEn}
	for i, b := range hint3Borders {
		bar := (i % 2) == 0
		scroll := (i % 2) == 1
		add(renderAskVariantWithHint(askEn, 40, b, bar, scroll, hint3Lines, "-hint3"))
		add(renderAskVariantWithHint(askZh, 40, b, !bar, !scroll, hint3Lines, "-hint3"))
		add(renderReviewVariantWithHint(revEn, 40, b, i%2 == 0, bar, scroll, hint3Lines, "-hint3"))
	}

	return out
}
