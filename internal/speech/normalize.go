package speech

import (
	"regexp"
	"strings"
)

var (
	// SenseVoice sometimes emits inline metadata tags like <|zh|><|NEUTRAL|><|Speech|><|woitn|>.
	reSenseVoiceTags = regexp.MustCompile(`<\|[^|\r\n]{1,32}\|>`)
	// Some ASR models (notably qwen3-asr) wrap recognized code terms in backticks.
	reInlineBackticks = regexp.MustCompile("`([^`\r\n]+)`")
)

// NormalizeText cleans raw ASR output for insertion into an input box:
//   - strips SenseVoice emotion/event tags (<|...|>)
//   - removes emoji / emotion symbols (including SenseVoice emotion emojis)
//   - removes backticks wrapping terms (from qwen3-asr)
//   - converts Traditional Chinese to Simplified Chinese for Whisper models
//   - strips C0/C1 control characters (preserving \n and \t) and trims whitespace
func NormalizeText(raw, model string) string {
	s := raw
	if isSenseVoiceModel(model) {
		s = reSenseVoiceTags.ReplaceAllString(s, "")
	}
	s = stripEmojis(s)
	s = reInlineBackticks.ReplaceAllString(s, "$1")
	if isWhisperModel(model) {
		s = TraditionalToSimplified(s)
	}
	s = stripControlChars(s)
	return strings.TrimSpace(s)
}

func isEmojiRune(r rune) bool {
	switch {
	case r >= 0x1F600 && r <= 0x1F64F: // Emoticons (😀-🙏)
		return true
	case r >= 0x1F300 && r <= 0x1F5FF: // Misc Symbols and Pictographs
		return true
	case r >= 0x1F680 && r <= 0x1F6FF: // Transport and Map Symbols
		return true
	case r >= 0x1F700 && r <= 0x1F77F: // Alchemical Symbols
		return true
	case r >= 0x1F780 && r <= 0x1F7FF: // Geometric Shapes Extended
		return true
	case r >= 0x1F800 && r <= 0x1F8FF: // Supplemental Arrows-C
		return true
	case r >= 0x1F900 && r <= 0x1F9FF: // Supplemental Symbols and Pictographs
		return true
	case r >= 0x1FA00 && r <= 0x1FAFF: // Chess / Symbols & Pictographs Extended-A
		return true
	case r >= 0x2600 && r <= 0x26FF: // Misc Symbols (☀-⛿)
		return true
	case r >= 0x2700 && r <= 0x27BF: // Dingbats
		return true
	case r == 0xFE0F || r == 0x20E3: // Emoji variation selector / combining enclosing keycap
		return true
	case r >= 0x1F1E6 && r <= 0x1F1FF: // Regional Indicator Symbols (flags)
		return true
	}
	return false
}

func stripEmojis(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if isEmojiRune(r) {
			continue
		}
		// Drop ZWJ (U+200D) when adjacent to an emoji sequence.
		if r == 0x200D {
			prevEmoji := i > 0 && isEmojiRune(runes[i-1])
			nextEmoji := i+1 < len(runes) && isEmojiRune(runes[i+1])
			if prevEmoji || nextEmoji {
				continue
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

func stripControlChars(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		// Drop C0 (0x00-0x1F), DEL (0x7F), and C1 (0x80-0x9F) control characters.
		if (r >= 0x00 && r <= 0x1F) || r == 0x7F || (r >= 0x80 && r <= 0x9F) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
