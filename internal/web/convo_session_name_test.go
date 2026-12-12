package web

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

func TestParseConvoLocateClaudeSessionName(t *testing.T) {
	sidClaude := "11111111-2222-4333-8444-555555555511"
	sidCodex := "11111111-2222-4333-8444-555555555522"
	out := strings.Join([]string{
		strings.Join([]string{
			"pid=101",
			"start=555",
			"fg=1",
			"procstart=555",
			"sid=" + sidClaude,
			`sname=前端布局审查 \"A\"`,
			"agent=claude",
			"HERDR_PANE_ID=w1:p1",
		}, "\n"),
		strings.Join([]string{
			"pid=202",
			"start=666",
			"fg=1",
			"procstart=666",
			"sid=" + sidCodex,
			"sname=should-ignore-on-bind",
			"agent=codex",
			"HERDR_PANE_ID=w1:p2",
		}, "\n"),
	}, "\x00") + "\x00"

	loc := parseConvoLocate(out)
	if len(loc.procs) != 2 {
		t.Fatalf("got %d procs, want 2", len(loc.procs))
	}
	if loc.procs[0].sessionName != `前端布局审查 "A"` {
		t.Fatalf("claude sessionName = %q, want %q", loc.procs[0].sessionName, `前端布局审查 "A"`)
	}
}

func TestProcSessionInfoOfExtractsName(t *testing.T) {
	sid := "11111111-2222-4333-8444-555555555533"
	bind := &convoBind{PID: 4242, Start: 777, Session: sid, Agent: "claude"}

	raw := []byte(fmt.Sprintf(`{"pid":4242,"sessionId":%q,"procStart":777,"status":"idle","name":"模块重构讨论","nameSource":"user","nameSince":"2026-12-13T01:00:00Z"}`, sid))
	status, name, matched := procSessionInfoOf(raw, bind)
	if !matched || status != "idle" || name != "模块重构讨论" {
		t.Fatalf("got (%q, %q, %v), want (idle, 模块重构讨论, true)", status, name, matched)
	}

	// Missing name returns empty string cleanly.
	rawNoName := []byte(fmt.Sprintf(`{"pid":4242,"sessionId":%q,"procStart":777,"status":"busy"}`, sid))
	status2, name2, matched2 := procSessionInfoOf(rawNoName, bind)
	if !matched2 || status2 != "busy" || name2 != "" {
		t.Fatalf("got (%q, %q, %v), want (busy, \"\", true)", status2, name2, matched2)
	}

	// Reused PID (mismatched procStart) must not match.
	rawOther := []byte(fmt.Sprintf(`{"pid":4242,"sessionId":%q,"procStart":999,"status":"idle","name":"其他会话"}`, sid))
	_, name3, matched3 := procSessionInfoOf(rawOther, bind)
	if matched3 || name3 != "" {
		t.Fatalf("mismatched procStart should not match: got name=%q matched=%v", name3, matched3)
	}
}

func TestConvoLocateShellJsonStrEsc(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	// Verify the POSIX shell extractor handles UTF-8, spaces, escaped quotes, and absent fields.
	script := `
json_after() {
  v=; r=${c#*\"$1\"}
  [ "$r" != "$c" ] || return 0
  while :; do case $r in ' '*) r=${r# };; *) break;; esac; done
  case $r in :*) r=${r#:};; *) return 0;; esac
  while :; do case $r in ' '*) r=${r# };; *) break;; esac; done
}
json_str_esc() {
  json_after "$1"; [ -n "$r" ] || return 0
  case $r in '"'*) r=${r#\"};; *) return 0;; esac
  v=
  while :; do
    case $r in
    *'"'*)
      _jsh=${r%%\"*}
      _jst=${r#*\"}
      _jsb=$_jsh _jso=0
      while :; do
        case $_jsb in *\\) _jsb=${_jsb%\\}; _jso=$((1 - _jso));; *) break;; esac
      done
      if [ "$_jso" = 1 ]; then
        v=$v$_jsh\"
        r=$_jst
      else
        v=$v$_jsh
        break
      fi ;;
    *) v=; break ;;
    esac
  done
}
c='{"pid":1,"sessionId":"11111111-2222-4333-8444-555555555511","name":"构建流水线 \"测试\"","nameSource":"user"}'
json_str_esc name
printf '%s\n' "$v"
c='{"pid":1,"sessionId":"11111111-2222-4333-8444-555555555511"}'
json_str_esc name
printf 'EMPTY:%s\n' "$v"
`
	out, err := exec.Command(sh, "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("sh failed: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("unexpected lines: %q", out)
	}
	if got := sanitizeClaudeSessionName(unescapeJSON(lines[0])); got != `构建流水线 "测试"` {
		t.Fatalf("decoded name = %q, want %q", got, `构建流水线 "测试"`)
	}
	if lines[1] != "EMPTY:" {
		t.Fatalf("absent name line = %q, want EMPTY:", lines[1])
	}
}
