package convo

import "strings"

// DialogReadiness reports whether a terminal screen capture shows a complete,
// unambiguous, ready-to-interact dialog for the given agent. Any incomplete
// frame, missing key-hint footer, ambiguous focus, or history-boundary
// conflict fails closed with Ready=false and a machine-readable Reason.
type DialogReadiness struct {
	Ready    bool            `json:"ready"`
	Reason   string          `json:"reason,omitempty"`
	Menu     *ParsedMenu     `json:"-"`
	Semantic *PromptSemantic `json:"-"`
}

// CheckDialogReady runs strict fail-closed dialog readiness checks for an
// explicit supported agent ("claude", "codex", "opencode", "agy", "devin")
// against rawScreen. Empty or unknown agent names fail closed immediately with
// Reason="unsupported_agent".
func CheckDialogReady(agent, rawScreen string) DialogReadiness {
	ag := strings.ToLower(strings.TrimSpace(agent))
	switch ag {
	case "claude", "codex", "opencode", "agy", "devin":
	default:
		return DialogReadiness{Ready: false, Reason: "unsupported_agent"}
	}

	rawNorm := strings.NewReplacer("\x00", "", "\r", "").Replace(rawScreen)
	plain := cleanMenuScreen(rawScreen)
	if strings.TrimSpace(plain) == "" {
		return DialogReadiness{Ready: false, Reason: "empty_screen"}
	}
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")

	switch ag {
	case "codex":
		cxLines, hasFooter, hasScrollBelow, ok := codexMenuLines(lines)
		if !ok {
			return DialogReadiness{Ready: false, Reason: "codex_invalid_tail"}
		}
		if !hasFooter {
			return DialogReadiness{Ready: false, Reason: "codex_missing_footer"}
		}
		m, ok := parseNumberedChoiceMenuAt(cxLines, true, hasFooter, hasScrollBelow, true, true)
		if !ok || m == nil {
			return DialogReadiness{Ready: false, Reason: "codex_menu_unreadable"}
		}
		if strings.TrimSpace(m.Subject) == "" {
			return DialogReadiness{Ready: false, Reason: "codex_missing_subject"}
		}
		return DialogReadiness{Ready: true, Menu: m}

	case "claude":
		sem, semOK := ParseClaudePromptSemantic(rawScreen)
		mStrict, mStrictOK := parseNumberedChoiceMenuAt(lines, false, false, false, true, true)
		if !mStrictOK {
			if mCur, curOK := parseCursorChoiceMenu(lines); curOK && mCur != nil {
				mStrict = mCur
				mStrictOK = true
			}
		}
		if semOK && sem != nil {
			if !sem.HasFooterCue {
				return DialogReadiness{Ready: false, Reason: "claude_missing_footer"}
			}
			if !mStrictOK || mStrict == nil {
				return DialogReadiness{Ready: false, Reason: "claude_dialog_not_ready"}
			}
			return DialogReadiness{Ready: true, Menu: mStrict, Semantic: sem}
		}
		if mStrictOK && mStrict != nil {
			return DialogReadiness{Ready: true, Menu: mStrict}
		}
		if _, mLooseOK := parseNumberedChoiceMenuAt(lines, false, false, false, true, false); mLooseOK {
			return DialogReadiness{Ready: false, Reason: "claude_missing_footer"}
		}
		return DialogReadiness{Ready: false, Reason: "claude_dialog_not_ready"}

	case "opencode":
		if m, ok := parseOpenCodeHorizontalMenu(rawNorm, plain); ok && m != nil {
			return DialogReadiness{Ready: true, Menu: m}
		}
		if m, ok := parseNumberedChoiceMenuAt(lines, false, false, false, true, true); ok && m != nil {
			return DialogReadiness{Ready: true, Menu: m}
		}
		return DialogReadiness{Ready: false, Reason: "opencode_dialog_not_ready"}

	case "agy":
		m, ok := ParseChoiceMenuFor("agy", rawScreen)
		if !ok || m == nil {
			return DialogReadiness{Ready: false, Reason: "agy_dialog_not_ready"}
		}
		return DialogReadiness{Ready: true, Menu: m}

	case "devin":
		m, ok := ParseChoiceMenuFor("devin", rawScreen)
		if !ok || m == nil {
			return DialogReadiness{Ready: false, Reason: "devin_dialog_not_ready"}
		}
		return DialogReadiness{Ready: true, Menu: m}
	}
	return DialogReadiness{Ready: false, Reason: "unsupported_agent"}
}
