package web

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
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

func TestProcSessionInfoOfNonStringNameKeepsStatus(t *testing.T) {
	sid := "11111111-2222-4333-8444-555555555544"
	bind := &convoBind{PID: 4242, Start: 777, Session: sid, Agent: "claude"}

	for _, nameVal := range []string{`123`, `{"label":"obj"}`, `["a","b"]`, `true`, `null`} {
		raw := []byte(fmt.Sprintf(
			`{"pid":4242,"sessionId":%q,"procStart":777,"status":"waiting","waitingFor":"permission prompt","name":%s}`,
			sid, nameVal,
		))
		status, name, matched := procSessionInfoOf(raw, bind)
		if !matched || status != "waiting:permission prompt" || name != "" {
			t.Fatalf("name=%s: got (%q, %q, %v), want (waiting:permission prompt, \"\", true)", nameVal, status, name, matched)
		}
	}
}

func TestConvoLocateShellJsonStrEscAndClip(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	helpers := `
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
clip_sname() {
  [ "${#v}" -le 50 ] && return 0
  v=$(printf '%s\n' "$v" | LC_ALL=C awk 'BEGIN{for(i=128;i<256;i++)ord[sprintf("%c",i)]=i}{
    s=$0
    if(length(s)>200){
      s=substr(s,1,200)
      n=length(s); c=0
      while(n>0){b=ord[substr(s,n,1)]; if(b>=128&&b<192){c++;n--}else break}
      if(n>0){b=ord[substr(s,n,1)]; need=(b>=240?4:(b>=224?3:(b>=192?2:1))); if(c+1<need) s=substr(s,1,n-1)}else if(c>0){s=""}
      n=length(s); bs=0
      while(n>0&&substr(s,n,1)=="\\"){bs++;n--}
      if(bs%2==1) s=substr(s,1,length(s)-1)
      if(match(s,/\\u([0-9a-fA-F]([0-9a-fA-F][0-9a-fA-F]?)?)?$/)){
        u=RSTART-1; bs=0
        while(u>0&&substr(s,u,1)=="\\"){bs++;u--}
        if(bs%2==0) s=substr(s,1,RSTART-1)
      }
    }
    printf "%s", s
  }')
}
`
	// 1. Short UTF-8 with escaped quotes and absent field.
	script := helpers + `
c='{"pid":1,"sessionId":"11111111-2222-4333-8444-555555555511","name":"构建流水线 \"测试\"","nameSource":"user"}'
json_str_esc name; clip_sname
printf '%s\n' "$v"
c='{"pid":1,"sessionId":"11111111-2222-4333-8444-555555555511"}'
json_str_esc name; clip_sname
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

	// 2. Long CJK (3-byte UTF-8), emoji (4-byte UTF-8), trailing \" at byte 200,
	//    and \u4e2d split at byte 200 must all clip to <=200 valid UTF-8 bytes.
	longCJK := strings.Repeat("模块测试", 60)                // 720 bytes
	longEmoji := "a" + strings.Repeat("🚀", 80)           // 321 bytes
	longQuoteAt200 := strings.Repeat("x", 199) + `\"end` // byte 200 is '\'
	longUnicodeAt200 := strings.Repeat("a", 197) + `\u4e2d`
	for _, tc := range []struct {
		label string
		raw   string
	}{
		{"cjk", longCJK},
		{"emoji", longEmoji},
		{"quote_boundary", longQuoteAt200},
		{"unicode_escape_boundary", longUnicodeAt200},
	} {
		cmd := helpers + fmt.Sprintf("c='{\"name\":\"%s\"}'\njson_str_esc name; clip_sname\nprintf '%%s' \"$v\"\n", tc.raw)
		gotBytes, err := exec.Command(sh, "-c", cmd).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: sh failed: %v\n%s", tc.label, err, gotBytes)
		}
		got := string(gotBytes)
		if len(got) == 0 || len(got) > 200 {
			t.Fatalf("%s: len=%d, want 1..200", tc.label, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("%s: clipped output is not valid UTF-8: %q", tc.label, got)
		}
		var decoded string
		if err := json.Unmarshal([]byte(`"`+got+`"`), &decoded); err != nil {
			t.Fatalf("%s: clipped output is not valid JSON string content (%q): %v", tc.label, got, err)
		}
	}

	// 3. Multiple sessions with huge names stay well under convoLocateMax (256 KiB).
	hugeDir := t.TempDir()
	hugeName := strings.Repeat("长会话名", 2500) // 30 KiB per session (600 KiB raw across 20 sessions)
	for i := 0; i < 20; i++ {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":"11111111-2222-4333-8444-%012d","procStart":100,"name":%q}`, 100+i, i+1, hugeName)
		if err := os.WriteFile(filepath.Join(hugeDir, fmt.Sprintf("%d.json", 100+i)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	multiScript := helpers + `
for f in "$1"/*.json; do
  c=$(head -c 65536 "$f" | tr -d '\n')
  json_str_esc name; clip_sname
  printf 'sname=%s\n\0' "$v"
done
`
	multiOut, err := exec.Command(sh, "-c", multiScript, "sh", hugeDir).CombinedOutput()
	if err != nil {
		t.Fatalf("multi-session sh failed: %v\n%s", err, multiOut)
	}
	if len(multiOut) >= convoLocateMax {
		t.Fatalf("20 long-name records produced %d bytes, exceeds convoLocateMax (%d)", len(multiOut), convoLocateMax)
	}
	if len(multiOut) > 20*220 {
		t.Fatalf("20 clipped sname records unexpectedly large: %d bytes", len(multiOut))
	}
	if got := strings.Count(string(multiOut), "sname="); got != 20 {
		t.Fatalf("got %d sname lines, want 20", got)
	}
}

func TestConvoBindSessionNameConcurrentReadRace(t *testing.T) {
	sid := "11111111-2222-4333-8444-555555555599"
	st := &convoState{
		agent: "claude",
		bind:  &convoBind{PID: 4242, Start: 777, Session: sid, Agent: "claude", SessionName: "initial"},
	}

	names := []string{"会话甲", "会话乙", "会话丙", ""}
	raws := make([][]byte, len(names))
	for i, nm := range names {
		raws[i] = []byte(fmt.Sprintf(`{"pid":4242,"sessionId":%q,"procStart":777,"status":"idle","name":%q}`, sid, nm))
	}

	var wg sync.WaitGroup
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				st.mu.Lock()
				_, sname, matched := procSessionInfoOf(raws[(i+id)%len(raws)], st.bind)
				if matched && (st.bind.Agent == "" || st.bind.Agent == "claude") && st.bind.SessionName != sname {
					cp := *st.bind
					cp.SessionName = sname
					st.bind = &cp
				}
				ans := convoAnswer{Gen: st.gen, Bind: cloneConvoBind(st.bind)}
				st.mu.Unlock()

				// Serialize response after unlocking (as apiConversation does).
				b, err := json.Marshal(ans)
				if err != nil {
					t.Errorf("marshal failed: %v", err)
					return
				}
				if len(b) == 0 {
					t.Errorf("empty json")
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
