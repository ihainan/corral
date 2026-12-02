package web

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
	// Even though the input box is visible below the short modal in models-kimi.txt,
	// ocScreenModelEffort must NOT treat it as an idle prompt.
	if mode, mod, eff := ocScreenModelEffort(string(kimiRaw)); mode != "" || mod != "" || eff != "" {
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
	mkIdle := func(modelLine string) string {
		return strings.Join([]string{
			"  OpenCode v2.2.6",
			"",
			"  ┃                                                                   ",
			"  ┃  Ask anything…                                                    ",
			"  ┃                                                                   ",
			"  ┃  " + modelLine,
			"  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀ ",
			"  ~/proj                                        tab agents · ctrl+p   ",
		}, "\n")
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
	origTries, origGap := ocSettleTries, ocSettleGap
	ocSettleTries, ocSettleGap = 2, 0
	t.Cleanup(func() { ocSettleTries, ocSettleGap = origTries, origGap })

	kimiFixtureBytes, err := os.ReadFile(filepath.Join("testdata", "opencode", "models-kimi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	kimiLines := strings.Split(strings.TrimRight(string(kimiFixtureBytes), "\n"), "\n")

	mkIdle := func(modelLine string) string {
		return strings.Join([]string{
			"  OpenCode v2.2.6",
			"",
			"  ┃                                                                   ",
			"  ┃  Ask anything…                                                    ",
			"  ┃                                                                   ",
			"  ┃  " + modelLine,
			"  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀ ",
			"  ~/proj                                        tab agents · ctrl+p   ",
		}, "\n")
	}

	// Render the real models-kimi.txt layout with ANSI background highlight on row sel (0..3).
	mkKimiModalANSI := func(q string, sel int, noResults bool) string {
		lines := append([]string(nil), kimiLines...)
		lines[0] = "\x1b[48;5;235m" + lines[0] + "\x1b[0m"
		lines[1] = "\x1b[48;5;235m" + strings.Repeat(" ", 41) + q + "\x1b[0m"
		if noResults {
			return strings.Join([]string{
				lines[0],
				lines[1],
				"\x1b[48;5;235m" + strings.Repeat(" ", 41) + "No results found\x1b[0m",
				lines[6],
				lines[7],
			}, "\n") + "\n"
		}
		for i := 0; i < 4; i++ {
			bg := "\x1b[48;5;235m"
			if i == sel {
				bg = "\x1b[48;5;33m" // highlighted cursor row
			}
			lines[2+i] = bg + lines[2+i] + "\x1b[0m"
		}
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
			if state == "modal" {
				return mkKimiModalANSI(query, sel, false)
			}
			return mkIdle(curModel)
		}
		io := ocModelIO{
			look: func() (string, string, error) {
				s := render()
				return s, rawLookDigest([]byte(s)), nil
			},
			command: func(text, rawDigest string) error {
				if rawDigest == "" || rawDigest != rawLookDigest([]byte(render())) {
					return &sshx.ExitError{Status: 10}
				}
				actions = append(actions, "cmd:"+text)
				if text == "/models" {
					state = "modal"
					query = "Search"
					sel = 0
				}
				return nil
			},
			typeRaw: func(text, screenDigest string) error {
				if screenDigest == "" || screenDigest != rawLookDigest([]byte(render())) {
					return &sshx.ExitError{Status: 10}
				}
				actions = append(actions, "type:"+text)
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
		want := "cmd:/models,type:Kimi K3,key:down,key:enter,key:ctrl+t"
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
				if state == "modal" {
					s := mkKimiModalANSI(query, 1, false)
					return s, rawLookDigest([]byte(s)), nil
				}
				s := mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
				return s, rawLookDigest([]byte(s)), nil
			},
			command: func(text, boxDigest string) error {
				state, query = "modal", "Search"
				return nil
			},
			typeRaw: func(text, screenDigest string) error {
				query = text
				return nil
			},
			key: func(k, digest string) error {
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
				if state == "modal" {
					s := mkKimiModalANSI(query, 0, strings.Contains(strings.ToLower(query), "missing"))
					return s, rawLookDigest([]byte(s)), nil
				}
				s := mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
				return s, rawLookDigest([]byte(s)), nil
			},
			command: func(text, boxDigest string) error {
				state, query = "modal", "Search"
				return nil
			},
			typeRaw: func(text, screenDigest string) error {
				query = text
				return nil
			},
			key: func(k, digest string) error {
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
			"                                         Select variant                                   esc",
			"                                          hello world",
			"                                         No results found",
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

	// 7. Transport error on /models command STILL triggers cleanupOC to close the modal.
	t.Run("command_transport_error_runs_cleanup", func(t *testing.T) {
		state := "idle"
		escCount := 0
		render := func() string {
			if state == "modal" {
				return mkKimiModalANSI("Search", 0, false)
			}
			return mkIdle("Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high")
		}
		io := ocModelIO{
			look: func() (string, string, error) {
				s := render()
				return s, rawLookDigest([]byte(s)), nil
			},
			command: func(text, rawDigest string) error {
				// Simulate /models reaching terminal and opening modal, then SSH response drops.
				state = "modal"
				return errors.New("ssh transport lost")
			},
			key: func(k, digest string) error {
				if digest != rawLookDigest([]byte(render())) {
					return &sshx.ExitError{Status: 10}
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
			"                                         Select variant                                   esc",
			"                                         Search",
			"                                         No results found",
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
}
