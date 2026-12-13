package convo

import (
	"testing"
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
			name:   "single_quotes_unescaped_newline_fail_closed",
			src:    "const r = await tools.exec_command({ cmd: 'echo a\necho b', sandbox_permissions: 'require_escalated' });",
			wantOK: false, // literal unescaped newline inside single-quoted string is invalid JS
		},
		{
			name:      "single_quotes_valid_escapes",
			src:       `const r = await tools.exec_command({ workdir: '/srv/work', cmd: 'printf \'a\nb\' "ok" \x21 \u0041 \u{1F680}', justification: 'it\'s needed', sandbox_permissions: 'require_escalated', login: true, tty: false, yield_time_ms: 1000, prefix_rule: ['printf'], });`,
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "printf 'a\nb' \"ok\" ! A 🚀",
			wantJust:  "it's needed",
			wantPerms: "require_escalated",
			wantWD:    "/srv/work",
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
			name:      "one_non_escalated_and_one_escalated_selects_escalated",
			src:       `const a = await tools.exec_command({cmd: "pwd"}); text(await tools.exec_command({cmd: "touch /srv/outside/a.txt", sandbox_permissions: "require_escalated", justification: "outside"}));`,
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "touch /srv/outside/a.txt",
			wantJust:  "outside",
			wantPerms: "require_escalated",
		},
		{
			name:     "single_non_escalated_call_allowed",
			src:      `text(await tools.exec_command({cmd: "git push origin main"}))`,
			wantOK:   true,
			wantTool: "exec_command",
			wantCmd:  "git push origin main",
		},
		{
			name:      "fake_call_in_string_and_comment_ignored",
			src:       `// tools.exec_command({cmd: "rm -rf /", sandbox_permissions: "require_escalated"})` + "\n" + `const s = "tools.exec_command({cmd: 'fake', sandbox_permissions: 'require_escalated'})"; await tools.exec_command({cmd: "touch /srv/outside/real.txt", sandbox_permissions: "require_escalated"});`,
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "touch /srv/outside/real.txt",
			wantPerms: "require_escalated",
		},
		{
			name:      "try_block_around_single_call_allowed",
			src:       `try { text(await tools.exec_command({cmd: "touch /srv/outside/a.txt", sandbox_permissions: "require_escalated"})); } catch (e) { text(String(e)); }`,
			wantOK:    true,
			wantTool:  "exec_command",
			wantCmd:   "touch /srv/outside/a.txt",
			wantPerms: "require_escalated",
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
			name:   "template_with_interpolation_fail_closed",
			src:    "const f = '/srv/outside/a.txt'; await tools.exec_command({cmd: `touch ${f}`, sandbox_permissions: 'require_escalated'})",
			wantOK: false,
		},
		{
			name:   "string_concatenation_fail_closed",
			src:    `await tools.exec_command({cmd: "touch " + "/srv/outside/a.txt", sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "variable_value_fail_closed",
			src:    `const c = "ls"; await tools.exec_command({cmd: c, sandbox_permissions: "require_escalated"})`,
			wantOK: false,
		},
		{
			name:   "variable_arg_fail_closed",
			src:    `const opts = {cmd: "ls"}; await tools.exec_command(opts)`,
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

func TestCodexToolsExecVariants(t *testing.T) {
	// Reordered keys, single quotes, shell_command, and justification should
	// produce a Bash tool with Detail and Title so ReplyDialog's pendingCall
	// check and conversation rows work identically to function_call.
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
