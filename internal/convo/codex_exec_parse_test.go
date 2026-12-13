package convo

import (
	"strings"
	"testing"
	"time"
)

func TestExtractCodexExecCallTable(t *testing.T) {
	tests := []struct {
		name      string
		src       string
		wantOK    bool
		wantTool  string
		wantCmd   string
		wantJust  string
		wantPerms string
		wantWD    string
	}{
		{
			name:      "codex_0177_sample_escalated",
			src:       "text(await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow.txt\",sandbox_permissions:\"require_escalated\",justification:\"目标文件在工作区外，是否允许执行这条 touch 命令？\"}))\n",
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "touch /srv/outside/outside-cxw-narrow.txt",
			wantJust:  "目标文件在工作区外，是否允许执行这条 touch 命令？",
			wantPerms: "require_escalated",
		},
		{
			name:     "bare_tools_exec_command",
			src:      `tools.exec_command({cmd: "ls -la"})`,
			wantOK:   true,
			wantTool: "exec_command",
			wantCmd:  "ls -la",
		},
		{
			name:      "text_parenthesized_await_dot_output",
			src:       `text((await tools.exec_command({cmd: "touch /srv/outside/a.txt", sandbox_permissions: "require_escalated"})).output);`,
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "touch /srv/outside/a.txt",
			wantPerms: "require_escalated",
		},
		{
			name:     "text_parenthesized_await_optional_output",
			src:      `text((await tools.exec_command({cmd: "touch /srv/outside/a.txt"}))?.output)`,
			wantOK:   true,
			wantTool: "exec_command",
			wantCmd:  "touch /srv/outside/a.txt",
		},
		{
			name:     "parenthesized_await_dot_output",
			src:      `(await tools.exec_command({cmd: "pwd", workdir: "/work"})).output`,
			wantOK:   true,
			wantTool: "exec_command",
			wantCmd:  "pwd",
			wantWD:   "/work",
		},
		{
			name:   "single_quotes_unescaped_newline_fail_closed",
			src:    "await tools.exec_command({ cmd: 'echo a\necho b', sandbox_permissions: 'require_escalated' });",
			wantOK: false, // literal unescaped newline inside single-quoted string is invalid JS
		},
		{
			name:      "single_quotes_valid_escapes",
			src:       `await tools.exec_command({ workdir: '/srv/work', cmd: 'printf \'a\nb\' "ok" \x21 \u0041 \u{1F680}', justification: 'it\'s needed', sandbox_permissions: 'require_escalated', login: true, tty: false, yield_time_ms: 1000, prefix_rule: ['printf'], });`,
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "printf 'a\nb' \"ok\" ! A 🚀",
			wantJust:  "it's needed",
			wantPerms: "require_escalated",
			wantWD:    "/srv/work",
		},
		{
			name:     "exact_command_preserves_carriage_return",
			src:      `await tools.exec_command({cmd:"printf 'a\rb'"})`,
			wantOK:   true,
			wantTool: "exec_command",
			wantCmd:  "printf 'a\rb'",
		},
		{
			name:      "double_quotes_surrogate_pair_and_line_continuation",
			src:       "await tools.exec_command({\"cmd\": \"echo \\\"hi\\\" \\\n\\uD83D\\uDE80\", \"sandbox_permissions\": \"require_escalated\"})",
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "echo \"hi\" 🚀",
			wantPerms: "require_escalated",
		},
		{
			name:      "template_literal_without_interpolation",
			src:       "await tools.exec_command({cmd: `python3 -c 'print(1)'\necho \\`ok\\` \\$HOME`, sandbox_permissions: `require_escalated`, workdir: `/tmp`})",
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "python3 -c 'print(1)'\necho `ok` $HOME",
			wantPerms: "require_escalated",
			wantWD:    "/tmp",
		},
		{
			name:      "template_literal_crlf_normalized",
			src:       "await tools.exec_command({cmd: `echo a\r\necho b`, sandbox_permissions: \"require_escalated\"})",
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "echo a\necho b",
			wantPerms: "require_escalated",
		},
		{
			name:      "array_cmd_argv",
			src:       `await tools.shell_command({cmd: ["touch", "/srv/outside/a.txt"], sandbox_permissions: "require_escalated", workdir: "/work"})`,
			wantOK:    true,
			wantTool:  "shell_command",
			wantCmd:   "touch /srv/outside/a.txt",
			wantPerms: "require_escalated",
			wantWD:    "/work",
		},
		{
			name:      "array_command_shell_lc",
			src:       `await tools.shell({command: ["/usr/bin/zsh", "-lc", "touch /srv/outside/b.txt"], sandbox_permissions: "require_escalated", cwd: "/work/demo"})`,
			wantOK:    true,
			wantTool:  "shell",
			wantCmd:   "touch /srv/outside/b.txt",
			wantPerms: "require_escalated",
			wantWD:    "/work/demo",
		},
		{
			name:     "local_shell_helper_with_comments_and_pragma",
			src:      "// @exec: {\"yield_time_ms\": 10000}\n/* run */ await tools.local_shell({ /* cmd */ cmd: \"ls -la\", // ok\n justification: null, workdir: undefined });",
			wantOK:   true,
			wantTool: "local_shell",
			wantCmd:  "ls -la",
		},
		{
			name:     "single_non_escalated_call_allowed",
			src:      `text(await tools.exec_command({cmd: "git push origin main"}))`,
			wantOK:   true,
			wantTool: "exec_command",
			wantCmd:  "git push origin main",
		},
		// --- Narrow bindable shape rejections (findings 1, 2, 3, 4, 5, 9) ---
		{
			name:   "variable_assignment_not_bindable",
			src:    `const r = await tools.exec_command({cmd: "pwd"});`,
			wantOK: false,
		},
		{
			name:   "two_calls_different_workdir_finding1_not_bindable",
			src:    `await tools.exec_command({cmd:"pwd",workdir:"/tmp/a"}); await tools.exec_command({cmd:"pwd",workdir:"/tmp/b",sandbox_permissions:"require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "notify_before_call_finding2_not_bindable",
			src:    `notify("Requesting approval"); text(await tools.exec_command({cmd:"pwd",sandbox_permissions:"require_escalated"}))`,
			wantOK: false,
		},
		{
			name:   "two_calls_newline_vs_space_finding3_not_bindable",
			src:    `await tools.exec_command({cmd:"echo a echo b"}); await tools.exec_command({cmd:"echo a\necho b",sandbox_permissions:"require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "if_with_regex_literal_finding4_not_bindable",
			src:    `if (false) /tools.exec_command({cmd:"printf phantom",sandbox_permissions:"require_escalated"})/; await tools.exec_command({cmd:"printf real"})`,
			wantOK: false,
		},
		{
			name:   "unicode_escape_in_tools_ident_finding4_not_bindable",
			src:    `t\u006fols.exec_command({cmd:"printf first",sandbox_permissions:"require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "unicode_escape_in_helper_ident_not_bindable",
			src:    `await tools.exec_\u0063ommand({cmd:"pwd"})`,
			wantOK: false,
		},
		{
			name:   "unicode_escape_in_key_ident_not_bindable",
			src:    `await tools.exec_command({c\u006dd:"pwd"})`,
			wantOK: false,
		},
		{
			name:   "unicode_escape_in_text_wrapper_not_bindable",
			src:    `t\u0065xt(await tools.exec_command({cmd:"pwd"}))`,
			wantOK: false,
		},
		{
			name:   "braceless_for_loop_finding5_not_bindable",
			src:    `for (let i=0; i<2; i++) await tools.exec_command({cmd:"pwd",sandbox_permissions:"require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "try_catch_wrapper_not_bindable",
			src:    `try { text(await tools.exec_command({cmd: "touch /srv/outside/a.txt", sandbox_permissions: "require_escalated"})); } catch (e) { text(String(e)); }`,
			wantOK: false,
		},
		{
			name:   "prior_string_statement_not_bindable",
			src:    `const s = "hello"; await tools.exec_command({cmd: "touch /srv/outside/real.txt", sandbox_permissions: "require_escalated"});`,
			wantOK: false,
		},
		{
			name:   "two_escalated_calls_fail_closed",
			src:    `await tools.exec_command({cmd: "touch /srv/outside/a.txt", sandbox_permissions: "require_escalated"}); await tools.exec_command({cmd: "touch /srv/outside/b.txt", sandbox_permissions: "require_escalated"});`,
			wantOK: false,
		},
		{
			name:   "two_non_escalated_calls_fail_closed",
			src:    `await tools.exec_command({cmd: "ls"}); await tools.exec_command({cmd: "pwd"});`,
			wantOK: false,
		},
		{
			name:   "unknown_static_prop_key_not_bindable",
			src:    `await tools.exec_command({cmd: "ls", extra_unknown_prop: "x"})`,
			wantOK: false,
		},
		{
			name:   "both_cmd_and_command_not_bindable",
			src:    `await tools.exec_command({cmd: "ls", command: "pwd"})`,
			wantOK: false,
		},
		{
			name:   "both_workdir_and_cwd_not_bindable",
			src:    `await tools.exec_command({cmd: "ls", workdir: "/a", cwd: "/b"})`,
			wantOK: false,
		},
		{
			name:   "trailing_chained_call_not_bindable",
			src:    `(await tools.exec_command({cmd: "ls"})).output.trim()`,
			wantOK: false,
		},
		{
			name:   "template_with_interpolation_fail_closed",
			src:    "await tools.exec_command({cmd: `touch ${f}`, sandbox_permissions: 'require_escalated'})",
			wantOK: false,
		},
		{
			name:   "string_concatenation_fail_closed",
			src:    `await tools.exec_command({cmd: "touch " + "/srv/outside/a.txt", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "variable_value_fail_closed",
			src:    `await tools.exec_command({cmd: c, sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "dynamic_unrelated_prop_not_bindable",
			src:    `await tools.exec_command({cmd: "ls", yield_time_ms: ms})`,
			wantOK: false,
		},
		{
			name:   "variable_arg_fail_closed",
			src:    `await tools.exec_command(opts)`,
			wantOK: false,
		},
		{
			name:   "spread_property_fail_closed",
			src:    `await tools.exec_command({...base, cmd: "ls", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "computed_property_fail_closed",
			src:    `await tools.exec_command({["cmd"]: "ls", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "shorthand_property_fail_closed",
			src:    `await tools.exec_command({cmd, sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "duplicate_key_fail_closed",
			src:    `await tools.exec_command({cmd: "a", cmd: "b", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "extra_argument_fail_closed",
			src:    `await tools.exec_command({cmd: "ls"}, extra)`,
			wantOK: false,
		},
		{
			name:   "bracket_access_tools_fail_closed",
			src:    `await tools["exec_command"]({cmd: "ls", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "aliased_tools_object_fail_closed",
			src:    `const t = tools; await t.exec_command({cmd: "ls", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "destructured_tools_fail_closed",
			src:    `const { exec_command } = tools; await exec_command({cmd: "ls"})`,
			wantOK: false,
		},
		{
			name:   "aliased_exec_helper_fail_closed",
			src:    `const run = tools.exec_command; await run({cmd: "ls"})`,
			wantOK: false,
		},
		{
			name:   "call_inside_for_loop_fail_closed",
			src:    `for (let i = 0; i < 2; i++) { await tools.exec_command({cmd: "touch /srv/outside/a.txt", sandbox_permissions: "require_escalated"}); }`,
			wantOK: false,
		},
		{
			name:   "call_inside_braceless_while_fail_closed",
			src:    `while (ok) await tools.exec_command({cmd: "touch /srv/outside/a.txt", sandbox_permissions: "require_escalated"});`,
			wantOK: false,
		},
		{
			name:   "call_inside_arrow_callback_fail_closed",
			src:    `[1, 2].map(async () => await tools.exec_command({cmd: "touch /srv/outside/a.txt", sandbox_permissions: "require_escalated"}))`,
			wantOK: false,
		},
		{
			name:   "non_string_in_cmd_array_fail_closed",
			src:    `await tools.exec_command({cmd: ["touch", 123], sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "legacy_octal_escape_fail_closed",
			src:    `await tools.exec_command({cmd: "echo \101", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "invalid_hex_escape_fail_closed",
			src:    `await tools.exec_command({cmd: "echo \xZZ", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "lone_surrogate_fail_closed",
			src:    `await tools.exec_command({cmd: "echo \uD800", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "unterminated_string_fail_closed",
			src:    `await tools.exec_command({cmd: "touch /srv/outside/a.txt`,
			wantOK: false,
		},
		{
			name:   "unterminated_block_comment_fail_closed",
			src:    `await tools.exec_command({/* oops cmd: "ls"})`,
			wantOK: false,
		},
		{
			name:   "empty_cmd_fail_closed",
			src:    `await tools.exec_command({cmd: "   ", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "no_exec_calls_at_all",
			src:    `await tools.apply_patch("*** Begin Patch\n*** End Patch")`,
			wantOK: false,
		},
		{
			name:   "exceeds_16kb_cap_fail_closed",
			src:    `await tools.exec_command({cmd: "` + strings.Repeat("a", maxCodexExecBindBytes) + `"})`,
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := extractCodexExecCall(tc.src)
			if ok != tc.wantOK {
				t.Fatalf("extractCodexExecCall ok=%v (got=%+v), want ok=%v", ok, got, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if tc.wantTool != "" && got.Tool != tc.wantTool {
				t.Errorf("Tool = %q, want %q", got.Tool, tc.wantTool)
			}
			if got.Cmd != tc.wantCmd {
				t.Errorf("Cmd = %q, want %q", got.Cmd, tc.wantCmd)
			}
			if got.Justification != tc.wantJust {
				t.Errorf("Justification = %q, want %q", got.Justification, tc.wantJust)
			}
			if got.SandboxPermissions != tc.wantPerms {
				t.Errorf("SandboxPermissions = %q, want %q", got.SandboxPermissions, tc.wantPerms)
			}
			if got.Workdir != tc.wantWD {
				t.Errorf("Workdir = %q, want %q", got.Workdir, tc.wantWD)
			}
		})
	}
}

func TestCodexExecLineageAndDisplayLenientDynamicProps(t *testing.T) {
	// Finding 8: unrelated dynamic properties (like yield_time_ms: ms) must not
	// drop a static `cmd` for herdr lineage or conversation display.
	src := `const ms=1000; text((await tools.exec_command({cmd:"herdr pane split --direction right",yield_time_ms:ms})).output)`
	cmds := ExtractCodexExecCommands(src)
	if len(cmds) != 1 || cmds[0] != "herdr pane split --direction right" {
		t.Fatalf("ExtractCodexExecCommands(dynamic unrelated prop) = %q, want [herdr pane split --direction right]", cmds)
	}
	// Approval binding must still reject this non-bindable script.
	if _, ok := extractCodexExecCall(src); ok {
		t.Fatal("extractCodexExecCall must still reject script with const + dynamic yield_time_ms")
	}

	// Dynamic prop before static cmd, plus spread property, plus dynamic cmd skipped.
	src2 := `const base={}; await tools.exec_command({...base, yield_time_ms: getMs(1, 2), cmd: "herdr workspace create --cwd /repo", onDone: () => { return 1; }}); await tools.exec_command({cmd: "herdr " + sub});`
	cmds2 := ExtractCodexExecCommands(src2)
	if len(cmds2) != 1 || cmds2[0] != "herdr workspace create --cwd /repo" {
		t.Fatalf("ExtractCodexExecCommands(spread+dynamic) = %q, want [herdr workspace create --cwd /repo]", cmds2)
	}
}

func TestCodexExecParsersLinearOnLargeAdversarialInputs(t *testing.T) {
	// Finding 9: both strict binding and display/lineage parsers must run in
	// linear time (never quadratic) on large repetitive or malformed inputs.
	manyCalls := strings.Repeat(`await tools.exec_command({cmd:"pwd"});`, 8000)
	t0 := time.Now()
	if _, ok := extractCodexExecCall(manyCalls); ok {
		t.Fatal("8000 calls must not be bindable")
	}
	if d := time.Since(t0); d > 200*time.Millisecond {
		t.Fatalf("extractCodexExecCall(8000 calls) took %v, want linear (<200ms)", d)
	}

	badUnicode := strings.Repeat(`tools.exec_command({cmd:"\u{"});`, 8000)
	t1 := time.Now()
	if cmds := ExtractCodexExecCommands(badUnicode); len(cmds) != 0 {
		t.Fatalf("ExtractCodexExecCommands(badUnicode) = %q, want empty", cmds)
	}
	if d := time.Since(t1); d > 500*time.Millisecond {
		t.Fatalf("ExtractCodexExecCommands(8000 bad \\u{) took %v, want linear (<500ms)", d)
	}

	unclosed := strings.Repeat(`tools.exec_command({cmd:"\u{`, 8000)
	t2 := time.Now()
	if cmds := ExtractCodexExecCommands(unclosed); len(cmds) != 0 {
		t.Fatalf("ExtractCodexExecCommands(unclosed) = %q, want empty", cmds)
	}
	if d := time.Since(t2); d > 500*time.Millisecond {
		t.Fatalf("ExtractCodexExecCommands(8000 unclosed) took %v, want linear (<500ms)", d)
	}
}

func TestCodexToolsExecVariants(t *testing.T) {
	// Reordered keys, single quotes, shell_command, and justification should
	// produce a Bash tool with Detail and Title so conversation rows work
	// identically to function_call.
	src := `text(await tools.shell_command({workdir: '/work', sandbox_permissions: 'require_escalated', cmd: 'touch /srv/outside/a.txt', justification: 'outside workspace'}))`
	ts := codexTools("exec", src)
	if len(ts) != 1 || ts[0].Name != "Bash" || ts[0].Detail != "touch /srv/outside/a.txt" || ts[0].Title != "outside workspace" {
		t.Fatalf("codexTools(shell_command) = %+v, want single Bash with detail and title", ts)
	}

	arrSrc := `await tools.shell({command: ["/usr/bin/zsh", "-lc", "echo hi"]})`
	ts2 := codexTools("exec", arrSrc)
	if len(ts2) != 1 || ts2[0].Name != "Bash" || ts2[0].Detail != "echo hi" {
		t.Fatalf("codexTools(shell array) = %+v, want single Bash with detail 'echo hi'", ts2)
	}
}
