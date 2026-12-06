package convo

import "testing"

func invalidUTF8DevinCases() []struct {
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
		{name: "truncated_3byte_2", raw: "\xe2\x80"},
		{name: "truncated_4byte_3", raw: "\xf0\x9f\x98"},
		{name: "overlong_2byte", raw: "\xc0\xaf"},
		{name: "surrogate_half", raw: "\xed\xa0\x80"},
		{name: "squares_then_0xff", raw: "\x1b[32m◼◼\x1b[2m◼\xff"},
		{name: "prompt_grey_trailing_0xff", raw: "\x1b[38;2;124;124;124m❭ \xff"},
		{name: "prompt_grey_truncated", raw: "❭ \x1b[90mAsk Devin \xe2\x80"},
		{name: "full_devin_box_invalid_utf8", raw: "────────────────────\n\x1b[38;2;124;124;124m❭ \xff\x1b[0m\n────────────────────\n"},
		{name: "picker_row_invalid_utf8", raw: "Select Model\n❯ claude-opus \x1b[32m◼◼\x1b[2m◼\xff\n↑↓ select · ↵ confirm · esc cancel\n"},
	}
}

func TestDevinScreenParsersInvalidUTF8NoPanic(t *testing.T) {
	for _, tc := range invalidUTF8DevinCases() {
		t.Run(tc.name, func(t *testing.T) {
			_ = countDevinFilledSquares(tc.raw)
			_ = devinLineAllGrey(tc.raw, true)
			_ = devinLineAllGrey(tc.raw, false)
			_ = ParseDevinScreen(tc.raw)
			_ = ParseDevinModelPicker(tc.raw)
			_, _ = DevinApprovalSelectedLabel(tc.raw)
			_, _ = DevinApprovalSelectedTarget(tc.raw)
		})
	}
}

func FuzzDevinScreenParsersInvalidUTF8(f *testing.F) {
	for _, tc := range invalidUTF8DevinCases() {
		f.Add(tc.raw)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			s = s[:4096]
		}
		_ = countDevinFilledSquares(s)
		_ = devinLineAllGrey(s, true)
		_ = devinLineAllGrey(s, false)
		_ = ParseDevinScreen(s)
		_ = ParseDevinModelPicker(s)
		_, _ = DevinApprovalSelectedLabel(s)
		_, _ = DevinApprovalSelectedTarget(s)
	})
}
