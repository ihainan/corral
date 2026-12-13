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
	helpers := convoLocateJSONHelpersSh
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
	//    \u4e2d split at byte 200, and escaped surrogate pairs (\ud83d\ude80)
	//    must all clip cleanly to <=200 valid UTF-8 bytes with no U+FFFD.
	longCJK := strings.Repeat("模块测试", 60)                // 720 bytes
	longEmoji := "a" + strings.Repeat("🚀", 80)           // 321 bytes
	longQuoteAt200 := strings.Repeat("x", 199) + `\"end` // byte 200 is '\'
	longUnicodeAt200 := strings.Repeat("a", 197) + `\u4e2d`
	for _, tc := range []struct {
		label       string
		raw         string
		wantDecoded string
	}{
		{"cjk", longCJK, ""},
		{"emoji", longEmoji, ""},
		{"quote_boundary", longQuoteAt200, ""},
		{"unicode_escape_boundary", longUnicodeAt200, ""},
		{"surrogate_pair_194a_rocket", strings.Repeat("a", 194) + `\ud83d\ude80`, strings.Repeat("a", 194)},
		{"surrogate_pair_194a_upper", strings.Repeat("a", 194) + `\uD83D\uDE80`, strings.Repeat("a", 194)},
		{"surrogate_pair_193a_rocket", strings.Repeat("a", 193) + `\ud83d\ude80`, strings.Repeat("a", 193)},
		{"surrogate_pair_192a_rocket", strings.Repeat("a", 192) + `\ud83d\ude80`, strings.Repeat("a", 192)},
		{"surrogate_pair_189a_rocket", strings.Repeat("a", 189) + `\ud83d\ude80`, strings.Repeat("a", 189)},
		{"surrogate_pair_188a_rocket_fits", strings.Repeat("a", 188) + `\ud83d\ude80`, strings.Repeat("a", 188) + "🚀"},
		{"escaped_backslash_before_high_surrogate_literal", strings.Repeat("a", 193) + `\\ud83d` + "zzz", strings.Repeat("a", 193) + `\ud83d`},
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
		if strings.ContainsRune(decoded, '\uFFFD') {
			t.Fatalf("%s: decoded string contains replacement char U+FFFD: raw=%q decoded=%q", tc.label, got, decoded)
		}
		if tc.wantDecoded != "" && decoded != tc.wantDecoded {
			t.Fatalf("%s: decoded = %q, want %q", tc.label, decoded, tc.wantDecoded)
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
