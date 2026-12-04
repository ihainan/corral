package web

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/sshx"
)

func TestOpenCodeModelsParsingAndRanking(t *testing.T) {
	rawModels := []byte(`{"data":[
		{"id":"gpt-6-sol","providerID":"openrouter","name":"GPT 6 Sol","variants":[{"id":"low"},{"id":"high"}]},
		{"id":"deepseek-v4-pro","providerID":"opencode-go","name":"DeepSeek V4 Pro","variants":[{"id":"low"},{"id":"medium"},{"id":"max"}]},
		{"id":"claude-opus-5-5","providerID":"devin","name":"Claude Opus 5.5","variants":[{"id":"low"},{"id":"high"}]}
	]}`)
	rawProvs := []byte(`{"data":[{"id":"opencode-go"},{"id":"openrouter"}]}`)

	models := parseOpenCodeModels(rawModels)
	provs := parseOpenCodeProviders(rawProvs)
	cur := ocSessionRef{Agent: "build", ProviderID: "devin", ModelID: "claude-opus-5-5", Variant: "high"}
	opts := ocModelOpts(models, provs, cur)

	if len(opts) != 2 {
		t.Fatalf("expected 2 filtered models (devin + opencode-go, excluding openrouter), got %d: %+v", len(opts), opts)
	}
	if opts[0].Label != "devin/claude-opus-5-5" || !opts[0].Current || len(opts[0].Efforts) != 2 {
		t.Fatalf("opts[0] = %+v", opts[0])
	}
	if opts[1].Label != "opencode-go/deepseek-v4-pro" || opts[1].Current || len(opts[1].Efforts) != 3 {
		t.Fatalf("opts[1] = %+v", opts[1])
	}

	p, id, ok := splitOpenCodeModelRef("opencode-go/deepseek-v4-pro")
	if !ok || p != "opencode-go" || id != "deepseek-v4-pro" {
		t.Fatalf("splitOpenCodeModelRef failed: %q %q %v", p, id, ok)
	}
	if _, _, ok := splitOpenCodeModelRef("bad-no-slash"); ok {
		t.Fatalf("expected false for missing slash")
	}
}

func TestOpenCodeDefaultModelCommand(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	// Command quotes cwd safely and uses python3 -I.
	cmdQuoted := ocDefaultModelCommand("/tmp/my proj's dir")
	if !strings.Contains(cmdQuoted, "python3 -I -c ") || !strings.Contains(cmdQuoted, `'/tmp/my proj'\''s dir'`) {
		t.Fatalf("unexpected ocDefaultModelCommand: %s", cmdQuoted)
	}

	runCmd := func(cwd, xdg string) string {
		t.Helper()
		c := exec.Command("sh", "-c", ocDefaultModelCommand(cwd))
		c.Env = append(os.Environ(), "XDG_CONFIG_HOME="+xdg, "HOME="+xdg)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("ocDefaultModelCommand failed: %v (out=%q)", err, string(out))
		}
		if len(out) > 256 {
			t.Fatalf("output exceeded 256 bytes: %d", len(out))
		}
		return strings.TrimSpace(string(out))
	}

	// 1. Project JSONC with apiKey secret and agent.build.model fallback:
	//    only the model ref is printed, never apiKey or other config fields.
	proj := t.TempDir()
	xdg := t.TempDir()
	jsonc := `{
		// default config with secret
		"provider": { "custom": { "options": { "apiKey": "sk-secret-DO-NOT-LEAK", "baseURL": "https://example.com/v1" } } },
		/* block comment */
		"agent": {
			"build": { "model": "devin/claude-opus-5-5", },
		},
	}`
	if err := os.WriteFile(filepath.Join(proj, "opencode.jsonc"), []byte(jsonc), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runCmd(proj, xdg)
	if got != "devin/claude-opus-5-5" {
		t.Fatalf("jsonc fallback got %q", got)
	}
	if strings.Contains(got, "sk-secret") {
		t.Fatalf("secret leaked in output: %q", got)
	}

	// 2. Top-level model takes precedence over agent.build.model.
	if err := os.WriteFile(filepath.Join(proj, "opencode.json"), []byte(`{"model":"opencode-go/deepseek-v4-pro","provider":{"x":{"apiKey":"sk-top"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runCmd(proj, xdg); got != "opencode-go/deepseek-v4-pro" {
		t.Fatalf("top-level model got %q", got)
	}

	// 3. Invalid model without provider/id yields empty output.
	emptyProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyProj, "opencode.json"), []byte(`{"model":"no-slash","apiKey":"sk-never"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runCmd(emptyProj, xdg); got != "" {
		t.Fatalf("invalid model should yield empty output, got %q", got)
	}
}

func TestParseOCModelPickerRealFixtures(t *testing.T) {
	openRaw, err := os.ReadFile(filepath.Join("testdata", "opencode", "models-open.txt"))
	if err != nil {
		t.Fatal(err)
	}
	pkOpen := parseOCModelPicker(string(openRaw))
	if !pkOpen.Open || pkOpen.Query != "" || len(pkOpen.Rows) < 10 {
		t.Fatalf("models-open parse failed: open=%v query=%q rows=%d", pkOpen.Open, pkOpen.Query, len(pkOpen.Rows))
	}
	if !pkOpen.Rows[0].Current || !strings.Contains(pkOpen.Rows[0].Name, "DeepSeek V4.1 Flash 1017") {
		t.Fatalf("expected row 0 to be current DeepSeek V4.1 Flash 1017, got %+v", pkOpen.Rows[0])
	}

	kimiRaw, err := os.ReadFile(filepath.Join("testdata", "opencode", "models-kimi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	pkKimi := parseOCModelPicker(string(kimiRaw))
	if !pkKimi.Open || pkKimi.Query != "kimi" || len(pkKimi.Rows) != 4 {
		t.Fatalf("models-kimi parse failed: %+v", pkKimi)
	}
	if pkKimi.Rows[0].Name != "Kimi K3" || pkKimi.Rows[0].Provider != "Default / OpenCode" ||
		pkKimi.Rows[1].Name != "Kimi K3" || pkKimi.Rows[1].Provider != "OpenCode Go" {
		t.Fatalf("models-kimi rows[0..1] = %+v", pkKimi.Rows[:2])
	}
	// Even though the input box is visible below the short modal in modal-select-model.ansi,
	// ocScreenModelEffort must NOT treat it as an idle prompt.
	kimiANSI, err := os.ReadFile(filepath.Join("testdata", "opencode", "modal-select-model.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	if mode, mod, eff := ocScreenModelEffort(string(kimiANSI)); mode != "" || mod != "" || eff != "" {
		t.Fatalf("ocScreenModelEffort must ignore screen while modal is open, got (%q,%q,%q)", mode, mod, eff)
	}

	// Query builder must use ONLY model name (never appending provider name).
	targetGo := ocModelTarget{ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "kimi-k3", Name: "Kimi K3"}
	if q := ocBuildPickerQuery(targetGo); q != "Kimi K3" {
		t.Fatalf("ocBuildPickerQuery = %q, want %q", q, "Kimi K3")
	}
	if idx := findOCModelRow(pkKimi, targetGo); idx != 1 {
		t.Fatalf("findOCModelRow(opencode-go/kimi-k3) = %d, want 1", idx)
	}
	targetDefault := ocModelTarget{ProviderID: "opencode", ProviderName: "OpenCode", ModelID: "kimi-k3", Name: "Kimi K3"}
	if idx := findOCModelRow(pkKimi, targetDefault); idx != 0 {
		t.Fatalf("findOCModelRow(opencode/kimi-k3) = %d, want 0", idx)
	}
}

func TestOpenCodeScreenMatchesTargetStrictProvider(t *testing.T) {
	mkIdleWithInput := func(inputText, modelLine string) string {
		if inputText == "" {
			inputText = "Ask anything…"
		}
		return strings.Join([]string{
			"  OpenCode v2.2.6",
			"",
			"  ┃                                                                   ",
			"  ┃  " + inputText,
			"  ┃                                                                   ",
			"  ┃  " + modelLine,
			"  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀ ",
			"  ~/proj                                        tab agents · ctrl+p   ",
		}, "\n")
	}
	mkIdle := func(modelLine string) string {
		return mkIdleWithInput("", modelLine)
	}
	goTarget := ocModelTarget{ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "kimi-k3", Name: "Kimi K3"}
	defTarget := ocModelTarget{ProviderID: "opencode", ProviderName: "OpenCode", ModelID: "kimi-k3", Name: "Kimi K3"}

	// Same display name under OpenCode (default) must NOT match opencode-go.
	if matched, _ := ocScreenMatchesTarget(mkIdle("Build · Kimi K3 OpenCode · high"), goTarget); matched {
		t.Fatalf("Kimi K3 OpenCode falsely matched opencode-go/kimi-k3")
	}
	// Same display name under OpenCode Go must NOT match opencode.
	if matched, _ := ocScreenMatchesTarget(mkIdle("Build · Kimi K3 OpenCode Go · high"), defTarget); matched {
		t.Fatalf("Kimi K3 OpenCode Go falsely matched opencode/kimi-k3")
	}
	// Exact provider matches succeed.
	if matched, eff := ocScreenMatchesTarget(mkIdle("Build · Kimi K3 OpenCode Go · high"), goTarget); !matched || eff != "high" {
		t.Fatalf("Kimi K3 OpenCode Go did not match opencode-go/kimi-k3: matched=%v eff=%q", matched, eff)
	}
}

func TestOpenCodeFreshModelPickerFlow(t *testing.T) {
	origTries, origGap, origStable := ocSettleTries, ocSettleGap, ocCleanupStableGap
	ocSettleTries, ocSettleGap, ocCleanupStableGap = 2, 0, 0
	t.Cleanup(func() { ocSettleTries, ocSettleGap, ocCleanupStableGap = origTries, origGap, origStable })

	kimiFixtureBytes, err := os.ReadFile(filepath.Join("testdata", "opencode", "models-kimi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	kimiLines := strings.Split(strings.TrimRight(string(kimiFixtureBytes), "\n"), "\n")

	mkIdleWithInput := func(inputText, modelLine string) string {
		if inputText == "" {
			inputText = "Ask anything…"
		}
		return strings.Join([]string{
			"  OpenCode v2.2.6",
			"",
			"  ┃                                                                   ",
			"  ┃  " + inputText,
			"  ┃                                                                   ",
			"  ┃  " + modelLine,
			"  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀ ",
			"  ~/proj                                        tab agents · ctrl+p   ",
		}, "\n")
	}
	mkIdle := func(modelLine string) string {
		return mkIdleWithInput("", modelLine)
	}

	// Render the real models-kimi.txt layout with OpenCode 2.2.6's inset ANSI
	// background-colored modal panel on columns [41, 93) and cursor highlight on row sel (0..3).
	padPanel := func(bg, content string) string {
		const w = 52
		if n := len([]rune(content)); n < w {
			content += strings.Repeat(" ", w-n)
		}
		return strings.Repeat(" ", 41) + bg + content + "\x1b[0m"
	}
	mkKimiModalANSI := func(q string, sel int, noResults bool) string {
		lines := append([]string(nil), kimiLines...)
		lines[0] = padPanel("\x1b[48;5;235m", strings.TrimPrefix(lines[0], strings.Repeat(" ", 41)))
		lines[1] = padPanel("\x1b[48;5;235m", q)
		if noResults {
			return strings.Join([]string{
				lines[0],
				lines[1],
				padPanel("\x1b[48;5;235m", "No results found"),
				padPanel("\x1b[48;5;235m", strings.TrimPrefix(lines[6], strings.Repeat(" ", 41))),
				padPanel("\x1b[48;5;235m", strings.TrimPrefix(lines[7], strings.Repeat(" ", 41))),
			}, "\n") + "\n"
		}
		for i := 0; i < 4; i++ {
			bg := "\x1b[48;5;235m"
			if i == sel {
				bg = "\x1b[48;5;33m" // highlighted cursor row
			}
			lines[2+i] = padPanel(bg, strings.TrimPrefix(lines[2+i], strings.Repeat(" ", 41)))
		}
		lines[6] = padPanel("\x1b[48;5;235m", strings.TrimPrefix(lines[6], strings.Repeat(" ", 41)))
		lines[7] = padPanel("\x1b[48;5;235m", strings.TrimPrefix(lines[7], strings.Repeat(" ", 41)))
		return strings.Join(lines, "\n") + "\n"
	}

	// 1. Real-fixture flow: select opencode-go/kimi-k3 (row 1, second "Kimi K3" row)
	//    verifying ONLY model name is typed, every press uses non-empty digest gate,
	//    cursor steps down from row 0 (Default / OpenCode) to row 1 (OpenCode Go),
	//    Enter confirms, and status bar updates.
	t.Run("select_same_name_target_provider_with_gated_steps", func(t *testing.T) {
		state := "idle"
		curModel := "Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high"
		query := ""
		sel := 0
		var actions []string
		render := func() string {
			switch state {
			case "modal":
				return mkKimiModalANSI(query, sel, false)
			case "typed":
				return mkIdleWithInput("/models", curModel)
			default:
				return mkIdle(curModel)
			}
		}
		io := ocModelIO{
			look: func() (string, string, error) {
				s := render()
				return s, rawLookDigest([]byte(s)), nil
			},
			typeRaw: func(text, screenDigest string) error {
				if screenDigest == "" || screenDigest != rawLookDigest([]byte(render())) {
					return &sshx.ExitError{Status: 10}
				}
				actions = append(actions, "type:"+text)
				if state == "idle" && text == "/models" {
					state = "typed"
					return nil
				}
				query = text
				sel = 0
				return nil
			},
			key: func(k, digest string) error {
				if digest == "" || digest != rawLookDigest([]byte(render())) {
					return &sshx.ExitError{Status: 10}
				}
				actions = append(actions, "key:"+k)
				switch {
				case state == "typed" && k == "enter":
					state = "modal"
					query = "Search"
					sel = 0
				case state == "modal" && k == "down":
					sel++
				case state == "modal" && k == "up":
					sel--
				case state == "modal" && k == "enter":
					state = "idle"
					if sel == 1 {
						curModel = "Build · Kimi K3 OpenCode Go · medium"
					} else {
						curModel = "Build · Kimi K3 OpenCode · medium"
					}
				case state == "modal" && k == "esc":
					state = "idle"
				case state == "idle" && k == "ctrl+t":
					curModel = strings.Replace(curModel, "· medium", "· high", 1)
				}
				return nil
			},
		}

		target := ocModelTarget{ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "kimi-k3", Name: "Kimi K3"}
		eff, err := ocModelPickerFlow(io, io, target, "high")
		if err != nil {
			t.Fatalf("ocModelPickerFlow failed: %v (actions=%v)", err, actions)
		}
		if eff != "high" || state != "idle" {
			t.Fatalf("eff=%q state=%q actions=%v", eff, state, actions)
		}
		want := "type:/models,key:enter,type:Kimi K3,key:down,key:enter,key:ctrl+t"
		if strings.Join(actions, ",") != want {
			t.Fatalf("actions = %s, want %s", strings.Join(actions, ","), want)
		}
	})

	// 2. Race guard (P1 #1): if user closes modal & types draft right before Enter,
	//    screen digest gate refuses with exit 10 and Enter is never delivered to draft.
	t.Run("modal_closed_before_enter_refused_by_gate", func(t *testing.T) {
		state := "idle"
		query := ""
		enterAttempted := false
		io := ocModelIO{
			look: func() (string, string, error) {
				switch state {
				case "modal":
					s := mkKimiModalANSI(query, 1, false)
					return s, rawLookDigest([]byte(s)), nil
				case "typed":
					s := mkIdleWithInput("/models", "Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
					return s, rawLookDigest([]byte(s)), nil
				default:
					s := mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
					return s, rawLookDigest([]byte(s)), nil
				}
			},
			typeRaw: func(text, screenDigest string) error {
				if state == "idle" && text == "/models" {
					state = "typed"
					return nil
				}
				query = text
				return nil
			},
			key: func(k, digest string) error {
				if state == "typed" && k == "enter" {
					state, query = "modal", "Search"
					return nil
				}
				if k == "enter" {
					enterAttempted = true
					// User closed modal in terminal before Enter arrived -> host gate returns exit 10.
					state = "idle"
					return &sshx.ExitError{Status: 10}
				}
				return nil
			},
		}
		target := ocModelTarget{ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "kimi-k3", Name: "Kimi K3"}
		_, err := ocModelPickerFlow(io, io, target, "")
		if !enterAttempted || !screenRefused(err) {
			t.Fatalf("expected screenRefused after race, enterAttempted=%v err=%v", enterAttempted, err)
		}
	})

	// 3. Search box echo with No results found does NOT match, AND if Esc fails to
	//    close the modal, returns errOCPickerStuck (never falsely claims modal exited).
	t.Run("stuck_modal_reports_picker_still_open", func(t *testing.T) {
		state := "idle"
		query := ""
		io := ocModelIO{
			look: func() (string, string, error) {
				switch state {
				case "modal":
					s := mkKimiModalANSI(query, 0, strings.Contains(strings.ToLower(query), "missing"))
					return s, rawLookDigest([]byte(s)), nil
				case "typed":
					s := mkIdleWithInput("/models", "Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
					return s, rawLookDigest([]byte(s)), nil
				default:
					s := mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
					return s, rawLookDigest([]byte(s)), nil
				}
			},
			typeRaw: func(text, screenDigest string) error {
				if state == "idle" && text == "/models" {
					state = "typed"
					return nil
				}
				query = text
				return nil
			},
			key: func(k, digest string) error {
				if state == "typed" && k == "enter" {
					state, query = "modal", "Search"
					return nil
				}
				// Simulate Esc having no effect so modal stays stuck open.
				return nil
			},
		}
		badTarget := ocModelTarget{ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "missing-model", Name: "Missing Model"}
		_, err := ocModelPickerFlow(io, io, badTarget, "")
		if !errors.Is(err, errOCPickerStuck) {
			t.Fatalf("stuck modal err = %v, want errOCPickerStuck", err)
		}
	})

	// 4. Raw-ANSI gate catches ANSI-only cursor moves AND short modal appearing over unchanged input box.
	t.Run("rawlook_rejects_ansi_cursor_move_and_short_modal", func(t *testing.T) {
		row0 := mkKimiModalANSI("Kimi K3", 0, false)
		row1 := mkKimiModalANSI("Kimi K3", 1, false)
		if lookDigest([]byte(row0)) != lookDigest([]byte(row1)) {
			t.Fatalf("sanity: plain lookDigest is identical across ANSI-only cursor move")
		}
		if rawLookDigest([]byte(row0)) == rawLookDigest([]byte(row1)) {
			t.Fatalf("rawLookDigest must differ when ANSI cursor highlight moves between rows")
		}
		idle := mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
		if rawLookDigest([]byte(idle)) == rawLookDigest([]byte(row0)) {
			t.Fatalf("rawLookDigest must differ between idle prompt and short modal over prompt")
		}
	})

	// 5. Truecolor foreground SGR (38;2;0;0;0 / 38;5;0 / 38:2::0:0:0) never corrupts bg highlight cursor detection.
	t.Run("truecolor_fg_sgr_preserves_cursor_detection", func(t *testing.T) {
		lines := []string{
			"                                         \x1b[48;2;20;20;20mSelect model                                     esc\x1b[0m",
			"                                         \x1b[48;2;20;20;20mKimi K3                                             \x1b[0m",
			"                                         \x1b[48;2;20;20;20;38;2;200;200;200mKimi K3                           Default / OpenCode\x1b[0m",
			// Selected row has bg 48;2;60;90;140 followed by black truecolor fg 38;2;0;0;0 (contains 0!) and 38;5;40 (contains 40!).
			"                                         \x1b[48;2;60;90;140;38;2;0;0;0mKimi K3\x1b[38;5;40m                                  OpenCode Go\x1b[0m",
			"                                         \x1b[48;2;20;20;20mConnect an integration    Usage        Favorite\x1b[0m",
		}
		pk := parseOCModelPicker(strings.Join(lines, "\n") + "\n")
		if !pk.Open || !pk.CursorKnown || pk.Selected != 1 {
			t.Fatalf("truecolor fg corrupted cursor detection: %+v", pk)
		}
	})

	// 6. Scoped modal detection: chat history containing "Permission required" does NOT hide Select model,
	//    and "Select variant" dialog (when Ctrl+T opens it) IS detected by ocAnyDialogOpen.
	t.Run("scoped_modal_detection_ignores_history_and_catches_select_variant", func(t *testing.T) {
		withHistory := "  Assistant earlier said: Permission required — Allow once.\n" + mkKimiModalANSI("Kimi K3", 1, false)
		pk := parseOCModelPicker(withHistory)
		if !pk.Open || !pk.CursorKnown || pk.Selected != 1 {
			t.Fatalf("history text hid open modal: %+v", pk)
		}
		if !ocAnyDialogOpen(withHistory) {
			t.Fatalf("ocAnyDialogOpen should be true for Select model with history text")
		}
		variantOpen := strings.Join([]string{
			padPanel("\x1b[48;5;235m", "Select variant                                   esc"),
			padPanel("\x1b[48;5;235m", " hello world"),
			padPanel("\x1b[48;5;235m", "No results found"),
			"                              ┃",
			"                              ┃  Ask anything… \"Fix a TODO\"",
			"                              ┃",
			"                              ┃  Build · Kimi K3 OpenCode Go",
			"                              ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀",
		}, "\n")
		if !ocAnyDialogOpen(variantOpen) {
			t.Fatalf("ocAnyDialogOpen failed to detect open Select variant dialog")
		}
		if m, mod, e := ocScreenModelEffort(variantOpen); m != "" || mod != "" || e != "" {
			t.Fatalf("ocScreenModelEffort must return empty when Select variant is open, got (%q,%q,%q)", m, mod, e)
		}
	})

	// 7. Transport error on /models Enter STILL triggers cleanupOC to close the modal.
	t.Run("command_transport_error_runs_cleanup", func(t *testing.T) {
		state := "idle"
		escCount := 0
		render := func() string {
			switch state {
			case "modal":
				return mkKimiModalANSI("Search", 0, false)
			case "typed":
				return mkIdleWithInput("/models", "Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
			default:
				return mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
			}
		}
		io := ocModelIO{
			look: func() (string, string, error) {
				s := render()
				return s, rawLookDigest([]byte(s)), nil
			},
			typeRaw: func(text, rawDigest string) error {
				if text == "/models" {
					state = "typed"
				}
				return nil
			},
			key: func(k, digest string) error {
				if digest != rawLookDigest([]byte(render())) {
					return &sshx.ExitError{Status: 10}
				}
				if state == "typed" && k == "enter" {
					// Simulate Enter reaching terminal and opening modal, then SSH response drops.
					state = "modal"
					return errors.New("ssh transport lost")
				}
				if k == "esc" {
					escCount++
					state = "idle"
				}
				return nil
			},
		}
		target := ocModelTarget{ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "kimi-k3", Name: "Kimi K3"}
		_, err := ocModelPickerFlow(io, io, target, "")
		if err == nil || errors.Is(err, errOCPickerStuck) || state != "idle" || escCount != 1 {
			t.Fatalf("expected cleanup to close modal after command transport error: err=%v state=%q escCount=%d", err, state, escCount)
		}
	})

	// 8. Ctrl+T opening Select variant on a variantless model cleans up the dialog cleanly.
	t.Run("variant_cycle_cleans_up_select_variant_modal", func(t *testing.T) {
		state := "idle"
		escCount := 0
		variantScr := strings.Join([]string{
			padPanel("\x1b[48;5;235m", "Select variant                                   esc"),
			padPanel("\x1b[48;5;235m", "Search"),
			padPanel("\x1b[48;5;235m", "No results found"),
		}, "\n")
		idleScr := mkIdle("Build · Kimi K3 OpenCode Go")
		render := func() string {
			if state == "variant" {
				return variantScr
			}
			return idleScr
		}
		io := ocModelIO{
			look: func() (string, string, error) {
				s := render()
				return s, rawLookDigest([]byte(s)), nil
			},
			key: func(k, digest string) error {
				if digest != rawLookDigest([]byte(render())) {
					return &sshx.ExitError{Status: 10}
				}
				if k == "ctrl+t" {
					state = "variant"
				} else if k == "esc" {
					escCount++
					state = "idle"
				}
				return nil
			},
		}
		_, err := ocCycleVariantFlow(io, io, "max")
		if !errors.Is(err, errNoEffort) || state != "idle" || escCount != 1 {
			t.Fatalf("expected errNoEffort with Select variant closed: err=%v state=%q escCount=%d", err, state, escCount)
		}
	})

	// 9. Review #7: ocMatchScreenModelWithNames uses provider display names to disambiguate
	//    custom providers offering same-named models (never falls back to wrong provider).
	t.Run("custom_provider_display_name_disambiguation", func(t *testing.T) {
		catalog := []ocModelItem{
			{ID: "kimi-k3", ProviderID: "proxy-a", Name: "Kimi K3"},
			{ID: "kimi-k3", ProviderID: "proxy-b", Name: "Kimi K3"},
		}
		provs := map[string]bool{"proxy-a": true, "proxy-b": true}
		provNames := map[string]string{
			"proxy-a": "Alpha Proxy",
			"proxy-b": "Team Gateway",
		}
		m, ok := ocMatchScreenModelWithNames("Kimi K3 Team Gateway", catalog, provs, provNames)
		if !ok || m.ProviderID != "proxy-b" || m.ID != "kimi-k3" {
			t.Fatalf("got (%+v, %v), want proxy-b/kimi-k3", m, ok)
		}
		// Unknown provider suffix must NOT misattribute to proxy-a.
		if m2, ok2 := ocMatchScreenModelWithNames("Kimi K3 Unknown Cloud", catalog, provs, provNames); ok2 {
			t.Fatalf("unknown provider suffix must not match, got %+v", m2)
		}
	})

	// 10. Round 5 #1: Enter after pasting /models is raw-ANSI gated; if an approval
	//     prompt replaces the input box during/after paste, Enter is NEVER sent.
	t.Run("enter_after_models_paste_aborts_on_approval", func(t *testing.T) {
		state := "idle"
		enterSent := false
		approvalScr := strings.Join([]string{
			"  OpenCode v2.2.6",
			"",
			"  Permission required",
			"  Allow running shell command?",
			"  Allow once    Allow always    Reject",
		}, "\n")
		io := ocModelIO{
			look: func() (string, string, error) {
				if state == "approval" {
					return approvalScr, rawLookDigest([]byte(approvalScr)), nil
				}
				s := mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
				return s, rawLookDigest([]byte(s)), nil
			},
			typeRaw: func(text, screenDigest string) error {
				if text == "/models" {
					// Approval dialog pops up before Enter can be sent.
					state = "approval"
				}
				return nil
			},
			key: func(k, digest string) error {
				if k == "enter" {
					enterSent = true
				}
				return nil
			},
		}
		target := ocModelTarget{ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "kimi-k3", Name: "Kimi K3"}
		_, err := ocModelPickerFlow(io, io, target, "")
		if err == nil {
			t.Fatalf("expected error when approval appears after /models paste")
		}
		if enterSent {
			t.Fatalf("Enter must NOT be delivered when approval appeared after /models paste")
		}
	})

	// 11. Round 6 #2: Pure geometric modal rectangle detection across all required
	//     fixtures (real Select model / Select variant / Commands, filtered variant
	//     with match & no Search/footer/No results, narrow 4-gap modal, box-bordered
	//     modal, CJK text inside modal, prose with "Select model  esc"+"No results found",
	//     prose with "Commands  esc", and idle screen with left-┃ user message + code block).
	t.Run("structural_dialog_detection_fixtures", func(t *testing.T) {
		readFix := func(name string) string {
			t.Helper()
			b, err := os.ReadFile(filepath.Join("testdata", "opencode", name))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		for _, openFix := range []string{
			"modal-select-model.ansi",
			"modal-select-variant-filtered.ansi",
			"modal-commands.ansi",
			"modal-narrow-4gap.ansi",
			"modal-bordered.txt",
			"variant-left-open.txt",
		} {
			scr := readFix(openFix)
			if !ocAnyDialogOpen(scr) {
				t.Fatalf("ocAnyDialogOpen(%s) = false, want true", openFix)
			}
			if m, mod, e := ocScreenModelEffort(scr); m != "" || mod != "" || e != "" {
				t.Fatalf("ocScreenModelEffort(%s) = (%q,%q,%q), want empty while modal open", openFix, m, mod, e)
			}
		}
		// Filtered Select variant sitting above "/models" in the bottom input box
		// must NOT let ocInputHoldsText approve sending Enter.
		filteredOverModels := strings.Replace(readFix("modal-select-variant-filtered.ansi"), `Ask anything… "Fix a TODO in the codebase"`, "/models", 1)
		if ocInputHoldsText(filteredOverModels, "/models") {
			t.Fatalf("ocInputHoldsText must return false when filtered Select variant modal is open")
		}
		// CJK characters (2 display cols each) inside search box stay column-aligned.
		cjkModal := strings.Join([]string{
			"          \x1b[48;2;26;26;26mSelect variant    esc\x1b[0m",
			"          \x1b[48;2;26;26;26m你好世界             \x1b[0m",
			"          \x1b[48;5;33m● High               \x1b[0m",
			"  ┃",
			"  ┃  Ask anything…",
			"  ┃",
			"  ┃  Build · Kimi K3",
			"  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀",
		}, "\n")
		if !ocAnyDialogOpen(cjkModal) {
			t.Fatalf("ocAnyDialogOpen failed on modal containing 2-col CJK text")
		}
		// Non-modal screens MUST all return false (zero false positives on prose,
		// left-┃ user messages, code blocks, or idle prompt).
		for _, closedFix := range []string{
			"prose-commands-esc.txt",
			"prose-select-model-esc.txt",
			"idle-clean.ansi",
		} {
			scr := readFix(closedFix)
			if ocAnyDialogOpen(scr) {
				t.Fatalf("ocAnyDialogOpen(%s) = true, want false", closedFix)
			}
		}
	})

	// 12. Round 5 #4: waitGroupCtx respects timeout when in-flight SSH goroutine is stuck.
	t.Run("waitGroupCtx_bounds_cleanup_wait", func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Add(1)
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		err := waitGroupCtx(ctx, &wg)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waitGroupCtx = %v, want context.DeadlineExceeded", err)
		}
	})

	// 13. Round 5 #5: cleanupOC double-read catches a delayed modal that paints between
	//     the first and second idle check after a transport error.
	t.Run("cleanup_double_read_catches_delayed_modal", func(t *testing.T) {
		idleScr := mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
		modalScr := mkKimiModalANSI("Search", 0, false)
		lookCount := 0
		escCount := 0
		modalOpen := false
		undo := ocModelIO{
			look: func() (string, string, error) {
				lookCount++
				// 1st read after transport error still looks idle; by 2nd read the delayed modal painted!
				if lookCount == 2 && escCount == 0 {
					modalOpen = true
				}
				if modalOpen {
					return modalScr, rawLookDigest([]byte(modalScr)), nil
				}
				return idleScr, rawLookDigest([]byte(idleScr)), nil
			},
			key: func(k, digest string) error {
				cur := idleScr
				if modalOpen {
					cur = modalScr
				}
				if digest != rawLookDigest([]byte(cur)) {
					return &sshx.ExitError{Status: 10}
				}
				if k == "esc" {
					escCount++
					modalOpen = false
				}
				return nil
			},
		}
		origErr := errors.New("transport dropped")
		err := cleanupOC(undo, origErr)
		if !errors.Is(err, origErr) || errors.Is(err, errOCPickerStuck) {
			t.Fatalf("cleanupOC = %v, want clean origErr", err)
		}
		if escCount != 1 {
			t.Fatalf("escCount = %d, want 1 (must catch delayed modal on 2nd read and close it)", escCount)
		}
		if lookCount < 4 {
			t.Fatalf("lookCount = %d, want >= 4 (initial idle + delayed modal + post-esc idle + stable confirm)", lookCount)
		}
	})
}
