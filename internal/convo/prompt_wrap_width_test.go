package convo

import (
	"strings"
	"testing"
)

// TestWrapRuneWidthTablesWellFormed verifies that the Bun-calibrated range
// tables are strictly sorted, non-overlapping, valid, and mutually disjoint.
func TestWrapRuneWidthTablesWellFormed(t *testing.T) {
	check := func(name string, tbl []wrapRuneRange) {
		t.Helper()
		for i, rg := range tbl {
			if rg.lo > rg.hi {
				t.Fatalf("%s[%d]: lo U+%04X > hi U+%04X", name, i, rg.lo, rg.hi)
			}
			if i > 0 && rg.lo <= tbl[i-1].hi {
				t.Fatalf("%s[%d]: U+%04X overlaps or is unsorted after U+%04X", name, i, rg.lo, tbl[i-1].hi)
			}
		}
	}
	check("wrapZeroWidthRanges", wrapZeroWidthRanges)
	check("wrapWideRanges", wrapWideRanges)

	for _, rg := range wrapWideRanges {
		for _, r := range []rune{rg.lo, rg.hi} {
			if wrapInRanges(r, wrapZeroWidthRanges) {
				t.Fatalf("U+%04X appears in both zero-width and wide tables", r)
			}
		}
	}
}

// TestWrapRuneWidthMatchesBunSamples spot-checks every Unicode category and
// boundary range against Bun v1.4.x stringWidth (visibleCodepointWidth,
// ambiguousIsNarrow=true), covering all categories where the legacy width
// helper previously diverged.
func TestWrapRuneWidthMatchesBunSamples(t *testing.T) {
	cases := []struct {
		name string
		r    rune
		want int
	}{
		// C0 controls, ASCII printable, DEL, C1 controls, Latin-1.
		{"NUL", 0x0000, 0},
		{"TAB", '\t', 0},
		{"LF", '\n', 0},
		{"ESC", 0x001B, 0},
		{"US", 0x001F, 0},
		{"space", ' ', 1},
		{"ASCII A", 'A', 1},
		{"ASCII tilde", '~', 1},
		{"DEL", 0x007F, 0},
		{"C1 start", 0x0080, 0},
		{"C1 end", 0x009F, 0},
		{"NBSP", 0x00A0, 1},
		{"section sign (Ambiguous)", 0x00A7, 1},
		{"copyright", 0x00A9, 1},
		{"soft hyphen", 0x00AD, 0},
		{"registered", 0x00AE, 1},

		// Combining marks (Mn/Me) and format controls (Cf).
		{"combining grave", 0x0300, 0},
		{"combining acute", 0x0301, 0},
		{"Hebrew accent Mn", 0x0591, 0},
		{"Arabic letter mark Cf", 0x061C, 0},
		{"Unicode 16 Arabic Mn", 0x0897, 0},
		{"ZWSP", 0x200B, 0},
		{"ZWNJ", 0x200C, 0},
		{"ZWJ", 0x200D, 0},
		{"RLO bidi Cf", 0x202E, 0},
		{"word joiner Cf", 0x2060, 0},
		{"PDI bidi Cf", 0x2069, 0},
		{"combining enclosing circle Me", 0x20DD, 0},
		{"combining keycap Me (visibleCodepointWidth=0, guarded by wrapUncertain)", 0x20E3, 0},
		{"VS15", 0xFE0E, 0},
		{"VS16", 0xFE0F, 0},
		{"BOM", 0xFEFF, 0},
		{"Unicode 16 Garay Mn", 0x10D69, 0},
		{"Shorthand format control Cf", 0x1BCA0, 0},
		{"Musical format control Cf", 0x1D173, 0},
		{"Tag character", 0xE0001, 0},
		{"VS supplement", 0xE0100, 0},

		// Hangul Jamo & Syllables.
		{"Hangul Choseong L start", 0x1100, 2},
		{"Hangul Choseong L", 0x1112, 2},
		{"Hangul Choseong L end", 0x115F, 2},
		{"Hangul Jungseong V filler", 0x1160, 0},
		{"Hangul Jungseong V", 0x1161, 0},
		{"Hangul Jongseong T end", 0x11FF, 0},
		{"Hangul Jamo Ext-A start", 0xA960, 2},
		{"Hangul Jamo Ext-A end", 0xA97C, 2},
		{"Hangul Syllable GA", 0xAC00, 2},
		{"Hangul Jamo Ext-B start", 0xD7B0, 0},
		{"Hangul Jamo Ext-B end", 0xD7FF, 0},

		// CJK, fullwidth/halfwidth punctuation, ambiguous symbols, gaps.
		{"CJK ideographic space", 0x3000, 2},
		{"CJK comma", '、', 2},
		{"CJK period", '。', 2},
		{"CJK corner bracket open", '「', 2},
		{"CJK corner bracket close", '」', 2},
		{"CJK half fill space", 0x303F, 1},
		{"CJK ideograph", '中', 2},
		{"Fullwidth exclamation", '！', 2},
		{"Fullwidth comma", '，', 2},
		{"Fullwidth A", 0xFF21, 2},
		{"Fullwidth cent", 0xFFE0, 2},
		{"Halfwidth katakana", 0xFF71, 1},
		{"Circled 10 on black square (Ambiguous)", 0x3248, 1},
		{"Circled 80 on black square (Ambiguous)", 0x324F, 1},
		{"Unassigned gap in CJK radicals", 0x2E9A, 1},
		{"Unassigned gap in Hiragana", 0x3040, 1},
		{"Unassigned gap in Small Form Variants", 0xFE53, 1},

		// Yijing (wide since Unicode 16) and box-drawing / punctuation (narrow).
		{"Yijing trigram", 0x2630, 2},
		{"Yijing monogram", 0x268A, 2},
		{"Yijing hexagram", 0x4DC0, 2},
		{"Box drawing horizontal", '─', 1},
		{"Box drawing vertical", '│', 1},
		{"Horizontal ellipsis", '…', 1},
		{"Em dash", '—', 1},
		{"Left curly quote", '“', 1},

		// Emoji presentation vs text presentation.
		{"Watch BMP emoji", 0x231A, 2},
		{"Check mark BMP emoji", '✅', 2},
		{"Star BMP emoji", '⭐', 2},
		{"Heavy heart (text default)", 0x2764, 1},
		{"Rocket SMP emoji", '🚀', 2},
		{"Grinning face SMP emoji", 0x1F600, 2},
		{"Unicode 16 harp emoji", 0x1FA89, 2},
		{"Skin tone modifier standalone", 0x1F3FB, 2},

		// Non-BMP narrow characters (previously misclassified as wide).
		{"Linear B syllable", 0x10000, 1},
		{"Ahom medial RA (Mc since Unicode 15.1)", 0x1171E, 1},
		{"Musical G clef", 0x1D11E, 1},
		{"Math bold A", 0x1D400, 1},
		{"Playing card ace of spades", 0x1F0A1, 1},
		{"Single regional indicator A", 0x1F1E6, 1},

		// Non-BMP wide characters (CJK extensions, Tangut, Tai Xuan Jing, Kana).
		{"Tangut ideograph", 0x17000, 2},
		{"Tai Xuan Jing", 0x1D300, 2},
		{"Mahjong red dragon", 0x1F004, 2},
		{"CJK Ext B start", 0x20000, 2},
		{"CJK Ext G start", 0x30000, 2},
		{"Plane 14 unassigned", 0xE1000, 1},
	}

	for _, tc := range cases {
		if got := wrapRuneWidth(tc.r); got != tc.want {
			t.Errorf("%s (U+%04X): wrapRuneWidth = %d, want %d", tc.name, tc.r, got, tc.want)
		}
	}

	// Ensure every codepoint where grapheme width can diverge from sum of
	// visibleCodepointWidth is marked uncertain.
	for _, r := range []rune{0x00AD, 0x200B, 0x200D, 0x20E3, 0xFE0E, 0xFE0F, 0x1F1E6, 0x1F3FB, 0xE0001} {
		if !wrapUncertain(r) {
			t.Errorf("U+%04X must be marked wrapUncertain", r)
		}
	}
}

// TestWrapRulesEdgeCases covers the wrapKeep / wrapAnsi rules aligned with
// Bun's wrapAnsi.cpp and real Claude Code screens:
//   - wide-leading long word when only 1 cell remains after the break space (bash-cjk 46 cols)
//   - bare CR and CRLF line breaks
//   - trailing spaces and whitespace-only lines
//   - tabs after wide CJK / combining marks
//   - combining marks at a wrap boundary
//   - long word after a full row under wrapTrim (remaining clamped to 0)
func TestWrapRulesEdgeCases(t *testing.T) {
	t.Run("wrapKeep wide-leading long word with 1 cell left", func(t *testing.T) {
		cmd := "printf '\\n# Bark 推送地址(含设备 key),config.yaml notifications 的 bark 频道用;值与 notify/.env 的 BARK_API_URL 相同，全角标点：「」、。！？\\nBARK_URL=%s\\n' \"$V\" >> .env && echo 完成"
		got := wrapRows(cmd, 42, wrapKeep)
		want := []string{
			"printf '\\n# Bark 推送地址(含设备",
			" key),config.yaml notifications 的 bark",
			" 频道用;值与 notify/.env 的 BARK_API_URL",
			" 相同，全角标点：「」、。！？\\nBARK_URL=%s",
			"\\n' \"$V\" >> .env && echo 完成",
		}
		if !wrapRowsEqual(got, want) {
			t.Fatalf("wrapRows(bash-cjk, 42, wrapKeep):\n got: %q\nwant: %q", got, want)
		}
	})

	t.Run("bare CR and CRLF break lines", func(t *testing.T) {
		got := wrapRows("alpha\rbeta\r\ngamma\ndelta", 40, wrapKeep)
		want := []string{"alpha", "beta", "gamma", "delta"}
		if !wrapRowsEqual(got, want) {
			t.Fatalf("CR/CRLF wrap: got %q, want %q", got, want)
		}
	})

	t.Run("whitespace-only line under wrapTrim", func(t *testing.T) {
		got := wrapRows("a\n   \t  \nb", 20, wrapTrim)
		want := []string{"a", "", "b"}
		if !wrapRowsEqual(got, want) {
			t.Fatalf("whitespace-only line: got %q, want %q", got, want)
		}
	})

	t.Run("tabs expand using Bun widths (CJK and combining mark)", func(t *testing.T) {
		// "中" = 2 cells -> tab expands to 6 spaces (next multiple of 8).
		if got := wrapExpandTabs("中\tx"); got != "中      x" {
			t.Fatalf("CJK tab expand = %q, want %q", got, "中      x")
		}
		// "e\u0301" = 1 cell -> tab expands to 7 spaces.
		if got := wrapExpandTabs("e\u0301\tx"); got != "e\u0301       x" {
			t.Fatalf("combining tab expand = %q, want %q", got, "e\u0301       x")
		}
	})

	t.Run("combining mark stays with its base in wrapKeep", func(t *testing.T) {
		// 4 cells wide: "abce\u0301f" -> "abce\u0301" (4 cells) + "f" (1 cell).
		got := wrapRows("abce\u0301f", 4, wrapKeep)
		want := []string{"abce\u0301", "f"}
		if !wrapRowsEqual(got, want) {
			t.Fatalf("combining mark wrapKeep: got %q, want %q", got, want)
		}
	})

	t.Run("wrapTrim long word after full row clamps remaining", func(t *testing.T) {
		// First word fills limit=6; next word has width 12 (> limit).
		// remaining must clamp to 0 (not -1), placing the second word on a new line.
		got := wrapRows("123456 "+strings.Repeat("x", 12), 6, wrapTrim)
		want := []string{"123456", "xxxxxx", "xxxxxx"}
		if !wrapRowsEqual(got, want) {
			t.Fatalf("wrapTrim after full row: got %q, want %q", got, want)
		}
	})

	t.Run("non-BMP narrow math symbol wraps at width 1", func(t *testing.T) {
		// 6 Mathematical Bold A (U+1D400, width 1 each) fit on a 6-cell row.
		s := strings.Repeat("\U0001D400", 6)
		got := wrapRows(s, 6, wrapKeep)
		if len(got) != 1 || got[0] != s {
			t.Fatalf("non-BMP narrow wrap: got %q, want 1 row", got)
		}
	})
}
