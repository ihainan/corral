package web

import (
	"testing"
	"unicode/utf8"
)

func invalidUTF8ScreenCases() []struct {
	name string
	raw  string
} {
	return []struct {
		name string
		raw  string
	}{
		{name: "single_0xff", raw: "\xff"},
		{name: "single_0xfe", raw: "\xfe"},
		{name: "continuation_0x80", raw: "\x80"},
		{name: "truncated_2byte", raw: "\xc3"},
		{name: "truncated_3byte_1", raw: "\xe2"},
		{name: "truncated_3byte_2", raw: "\xe2\x80"},
		{name: "truncated_4byte_3", raw: "\xf0\x9f\x98"},
		{name: "overlong_2byte", raw: "\xc0\xaf"},
		{name: "surrogate_half", raw: "\xed\xa0\x80"},
		{name: "sgr_then_0xff", raw: "\x1b[2m>\x1b[90m \xff"},
		{name: "sgr_bg_then_truncated", raw: "\x1b[48;2;30;30;30mhello \xe2\x80"},
		{name: "agy_box_trailing_0xff", raw: "╭──────────╮\n│ \x1b[90m> \xff\x1b[0m │\n╰──────────╯\n"},
		{name: "agy_box_truncated_utf8", raw: "──────────\n> \x1b[2mplaceholder\xe2\x80\n──────────\n"},
		{name: "opencode_modal_invalid_utf8", raw: "\x1b[48;5;236m  Select model \xff\x1b[0m\n\x1b[7m  Claude \xf0\x9f\x98\x1b[0m\n\x1b[48;2;10;20;30m  \xc3\x1b[0m"},
	}
}

func TestScreenParsersInvalidUTF8NoPanic(t *testing.T) {
	// Verify utf8DecodeFirst contract on empty, valid, invalid, and truncated inputs.
	if r, sz := utf8DecodeFirst(""); r != 0 || sz != 0 {
		t.Fatalf("utf8DecodeFirst(\"\") = (%U, %d), want (0, 0)", r, sz)
	}
	if r, sz := utf8DecodeFirst("中x"); r != '中' || sz != 3 {
		t.Fatalf("utf8DecodeFirst(\"中x\") = (%U, %d), want ('中', 3)", r, sz)
	}
	for _, bad := range []string{"\xff", "\xfe", "\x80", "\xc3", "\xe2\x80", "\xf0\x9f\x98"} {
		r, sz := utf8DecodeFirst(bad)
		if r != utf8.RuneError || sz != 1 {
			t.Fatalf("utf8DecodeFirst(%q) = (%U, %d), want (RuneError, 1)", bad, r, sz)
		}
	}

	for _, tc := range invalidUTF8ScreenCases() {
		t.Run(tc.name, func(t *testing.T) {
			_ = agyLineAllGrey(tc.raw, true)
			_ = agyLineAllGrey(tc.raw, false)
			_ = agyIdleInputColor(tc.raw)
			_ = ocModalRowBGSig(tc.raw, 0, 80)
			_ = parseOCTermLine(tc.raw)
			_ = ocAnyDialogOpen(tc.raw)
			_ = ocModalRectOpen(tc.raw)
			_ = ocInputHoldsText(tc.raw, "hello")
			_, _, _ = ocScreenModelEffort(tc.raw)
			_, _ = codexLineAllGrey(tc.raw, true)
			_, _ = codexLineAllGrey(tc.raw, false)
			_ = allDim(tc.raw, "› ")
		})
	}
}

func FuzzScreenParsersInvalidUTF8(f *testing.F) {
	for _, tc := range invalidUTF8ScreenCases() {
		f.Add(tc.raw)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			s = s[:4096]
		}
		_ = agyLineAllGrey(s, true)
		_ = agyLineAllGrey(s, false)
		_ = agyIdleInputColor(s)
		_ = ocModalRowBGSig(s, 0, 80)
		_ = parseOCTermLine(s)
		_ = ocAnyDialogOpen(s)
		_ = ocModalRectOpen(s)
		_ = ocInputHoldsText(s, "test")
		_, _, _ = ocScreenModelEffort(s)
		_, _ = codexLineAllGrey(s, true)
		_ = allDim(s, "› ")
	})
}
