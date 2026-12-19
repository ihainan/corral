package convo

import (
	"strings"
	"testing"
)

func TestCheckDialogReadyMatchesDialogScopeMatrix(t *testing.T) {
	cases := loadDialogScopeCases(t)
	for _, tc := range cases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			rd := CheckDialogReady(tc.Agent, tc.Screen)
			if tc.ExpectOK {
				if !rd.Ready {
					t.Fatalf("CheckDialogReady(%q) Ready=false (reason=%q), want Ready=true", tc.Agent, rd.Reason)
				}
				if rd.Menu == nil {
					t.Fatalf("CheckDialogReady(%q) returned nil Menu on ready screen", tc.Agent)
				}
				if tc.Agent == "claude" && rd.Semantic == nil {
					t.Fatalf("CheckDialogReady(claude) returned nil Semantic on ready Claude prompt")
				}
			} else {
				if rd.Ready {
					t.Fatalf("CheckDialogReady(%q) unexpectedly Ready=true: menu=%+v sem=%+v", tc.Agent, rd.Menu, rd.Semantic)
				}
				if rd.Reason == "" {
					t.Fatalf("CheckDialogReady(%q) returned empty Reason when Ready=false", tc.Agent)
				}
			}
		})
	}
}

func TestCheckDialogReadyStrictFooterAndNegativeCases(t *testing.T) {
	// Codex missing key-hint footer MUST fail closed with codex_missing_footer.
	codexNoFooter := strings.Join([]string{
		"  Would you like to run the following command?",
		"",
		"  $ echo hi",
		"",
		"  › 1. Yes, proceed (y)",
		"    2. No, and tell Codex what to do differently (esc)",
	}, "\n")
	if rd := CheckDialogReady("codex", codexNoFooter); rd.Ready || rd.Reason != "codex_missing_footer" {
		t.Fatalf("CheckDialogReady(codex, no footer) = %+v, want Ready=false reason=codex_missing_footer", rd)
	}

	// Codex with valid footer MUST be ready.
	codexWithFooter := codexNoFooter + "\n\n  Press enter to confirm or esc to cancel\n"
	if rd := CheckDialogReady("codex", codexWithFooter); !rd.Ready || rd.Menu == nil {
		t.Fatalf("CheckDialogReady(codex, with footer) = %+v, want Ready=true", rd)
	}

	// Empty screen fails closed.
	if rd := CheckDialogReady("claude", "   \n\n"); rd.Ready || rd.Reason != "empty_screen" {
		t.Fatalf("CheckDialogReady(empty) = %+v, want Ready=false reason=empty_screen", rd)
	}

	// Devin with plain ASCII "enter confirm" fails closed.
	devinBad := strings.Join([]string{
		" ● Running command",
		" └ $ pwd",
		"  Allow",
		"❭ Deny",
		"↑↓ select · enter confirm · esc cancel",
	}, "\n")
	if rd := CheckDialogReady("devin", devinBad); rd.Ready {
		t.Fatalf("CheckDialogReady(devin, enter confirm) = %+v, want Ready=false", rd)
	}

	// Devin with real "↵ confirm" succeeds.
	devinGood := strings.Replace(devinBad, "enter confirm", "↵ confirm", 1)
	if rd := CheckDialogReady("devin", devinGood); !rd.Ready || rd.Menu == nil || rd.Menu.Selected != 1 {
		t.Fatalf("CheckDialogReady(devin, ↵ confirm) = %+v, want Ready=true Selected=1", rd)
	}

	// Antigravity unfinished preview without footer fails closed.
	agyIncomplete := strings.Join([]string{
		"────────────────",
		" Run this command?",
		"   cat <<'EOF'",
		"   › 1. Preview only",
		"        7. Detail",
		"     2. Cancel",
	}, "\n")
	if rd := CheckDialogReady("agy", agyIncomplete); rd.Ready {
		t.Fatalf("CheckDialogReady(agy, incomplete) = %+v, want Ready=false", rd)
	}

	// OpenCode new card empty sidebar after blank line fails closed, while
	// same-card single blank sidebar row before path footer succeeds.
	ocStale := strings.Join([]string{
		"  ┃",
		"  ┃  \x1b[33m△ Permission required\x1b[0m",
		"  ┃",
		"  ┃  $ echo old",
		"  ┃",
		"  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm",
		"  ┃                                                  ~/sample-project",
		"",
		"  ┃",
	}, "\n")
	if rd := CheckDialogReady("opencode", ocStale); rd.Ready {
		t.Fatalf("CheckDialogReady(opencode, stale above empty bar) = %+v, want Ready=false", rd)
	}
	ocSameCard := strings.Join([]string{
		"  ┃",
		"  ┃  \x1b[33m△ Permission required\x1b[0m",
		"  ┃",
		"  ┃  $ pwd",
		"  ┃",
		"  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm",
		"  ┃",
		"  ┃                                                  ~/sample-project",
	}, "\n")
	if rd := CheckDialogReady("opencode", ocSameCard); !rd.Ready || rd.Menu == nil || rd.Menu.Selected != 0 {
		t.Fatalf("CheckDialogReady(opencode, same-card blank bar) = %+v, want Ready=true Selected=0", rd)
	}
}
