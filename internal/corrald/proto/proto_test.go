package proto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	want := Request{
		ID:     42,
		Method: MethodDaemonHello,
		Params: json.RawMessage(`{"gateway":"gw.example"}`),
	}
	if err := WriteJSON(&buf, want); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	var got Request
	if err := ReadJSON(&buf, &got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if got.ID != want.ID || got.Method != want.Method || string(got.Params) != string(want.Params) {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", got, want)
	}
}

func TestFrameLargePayloadUpToLimit(t *testing.T) {
	// Test payload larger than the 64 KiB fast-path buffer and up to MaxFrameSize.
	pad := strings.Repeat("a", 128<<10)
	payload, err := json.Marshal(map[string]string{"pad": pad})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, payload); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	got, err := ReadFrame(&buf)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: len %d vs %d", len(got), len(payload))
	}
}

func TestFrameRejectsOversized(t *testing.T) {
	// WriteFrame rejects > 4 MiB.
	tooBig := make([]byte, MaxFrameSize+1)
	if err := WriteFrame(&bytes.Buffer{}, tooBig); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("WriteFrame oversized: got %v, want ErrFrameTooLarge", err)
	}

	// ReadFrame rejects header claiming > 4 MiB without trying to allocate.
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], MaxFrameSize+1)
	if _, err := ReadFrame(bytes.NewReader(hdr[:])); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("ReadFrame oversized: got %v, want ErrFrameTooLarge", err)
	}

	// Zero-length frame is rejected on both sides.
	if err := WriteFrame(&bytes.Buffer{}, nil); !errors.Is(err, ErrEmptyFrame) {
		t.Fatalf("WriteFrame empty: got %v, want ErrEmptyFrame", err)
	}
	binary.BigEndian.PutUint32(hdr[:], 0)
	if _, err := ReadFrame(bytes.NewReader(hdr[:])); !errors.Is(err, ErrEmptyFrame) {
		t.Fatalf("ReadFrame zero: got %v, want ErrEmptyFrame", err)
	}
}

func TestFramePartialAndEOF(t *testing.T) {
	// Clean EOF before header.
	if _, err := ReadFrame(bytes.NewReader(nil)); !errors.Is(err, io.EOF) {
		t.Fatalf("empty reader: got %v, want io.EOF", err)
	}

	// Partial header (2 bytes).
	if _, err := ReadFrame(bytes.NewReader([]byte{0x00, 0x00})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("partial header: got %v, want io.ErrUnexpectedEOF", err)
	}

	// Header claims 20 bytes, only 5 bytes present.
	var buf bytes.Buffer
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], 20)
	buf.Write(hdr[:])
	buf.WriteString(`{"id"`)
	if _, err := ReadFrame(&buf); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("partial body: got %v, want io.ErrUnexpectedEOF", err)
	}

	// Header claims 5 bytes, 0 body bytes present.
	buf.Reset()
	binary.BigEndian.PutUint32(hdr[:], 5)
	buf.Write(hdr[:])
	if _, err := ReadFrame(&buf); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("missing body: got %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestFrameRejectsInvalidJSONAndUTF8(t *testing.T) {
	cases := []struct {
		name    string
		payload []byte
	}{
		{"truncated json", []byte(`{"id":1`)},
		{"garbage", []byte(`not-json`)},
		{"invalid utf8", []byte{'"', 0xff, 0xfe, '"'}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := WriteFrame(&buf, tc.payload); err != nil {
				t.Fatalf("WriteFrame: %v", err)
			}
			if _, err := ReadFrame(&buf); !errors.Is(err, ErrInvalidJSON) {
				t.Fatalf("ReadFrame(%s): got %v, want ErrInvalidJSON", tc.name, err)
			}
		})
	}
}

func TestScopeGrewAllRules(t *testing.T) {
	base := DefaultManifest()

	// Identical manifest -> no growth.
	if got := ScopeGrew(base, DefaultManifest()); len(got) != 0 {
		t.Fatalf("identical manifest reported growth: %v", got)
	}

	// Reordered slices -> no growth.
	reordered := DefaultManifest()
	reordered.Reads = make([]string, len(base.Reads))
	for i := range base.Reads {
		reordered.Reads[i] = base.Reads[len(base.Reads)-1-i]
	}
	reordered.Actions = []string{ActionAnswerCard, ActionPaneInput}
	if got := ScopeGrew(base, reordered); len(got) != 0 {
		t.Fatalf("reordered manifest reported growth: %v", got)
	}

	// Shrinking reads/actions or lowering budget -> no growth.
	shrunk := DefaultManifest()
	shrunk.Reads = shrunk.Reads[:3]
	shrunk.Actions = shrunk.Actions[:1]
	shrunk.Budget = Budget{RSSMB: 40, DiskMB: 20, LogMB: 5}
	if got := ScopeGrew(base, shrunk); len(got) != 0 {
		t.Fatalf("shrunk manifest reported growth: %v", got)
	}

	cases := []struct {
		name   string
		mutate func(*Manifest)
		want   []string
	}{
		{
			name:   "new read category",
			mutate: func(m *Manifest) { m.Reads = append(m.Reads, "agent-logs:cursor") },
			want:   []string{"reads:agent-logs:cursor"},
		},
		{
			name:   "new action category",
			mutate: func(m *Manifest) { m.Actions = append(m.Actions, "model-switch") },
			want:   []string{"actions:model-switch"},
		},
		{
			name:   "new write outside self",
			mutate: func(m *Manifest) { m.Writes = append(m.Writes, "claude-settings") },
			want:   []string{"writes:claude-settings"},
		},
		{
			name:   "new egress destination",
			mutate: func(m *Manifest) { m.Egress = append(m.Egress, "internet") },
			want:   []string{"egress:internet"},
		},
		{
			name:   "rss budget increased",
			mutate: func(m *Manifest) { m.Budget.RSSMB = 60 },
			want:   []string{"budget:rss_mb"},
		},
		{
			name:   "disk budget increased",
			mutate: func(m *Manifest) { m.Budget.DiskMB = 50 },
			want:   []string{"budget:disk_mb"},
		},
		{
			name:   "log budget increased",
			mutate: func(m *Manifest) { m.Budget.LogMB = 20 },
			want:   []string{"budget:log_mb"},
		},
		{
			name:   "new optional capability",
			mutate: func(m *Manifest) { m.Optional = append(m.Optional, "approval-hook") },
			want:   []string{"optional:approval-hook"},
		},
		{
			name:   "schema bump",
			mutate: func(m *Manifest) { m.Schema = 2 },
			want:   []string{"schema:2"},
		},
		{
			name: "multiple expansions deduplicated and ordered",
			mutate: func(m *Manifest) {
				m.Reads = append(m.Reads, "env:FOO", "env:BAR", "env:FOO")
				m.Actions = append(m.Actions, "mode-switch")
				m.Budget.RSSMB = 100
				m.Optional = append(m.Optional, "hook:ask")
			},
			want: []string{
				"reads:env:BAR",
				"reads:env:FOO",
				"actions:mode-switch",
				"budget:rss_mb",
				"optional:hook:ask",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next := DefaultManifest()
			tc.mutate(&next)
			got := ScopeGrew(base, next)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ScopeGrew: got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClassifyScopeItem(t *testing.T) {
	tests := []struct {
		name string
		item string
		want ScopeRisk
	}{
		// Low risk: agent logs, pane screens, non-secret env vars.
		{name: "agent logs pi", item: "reads:agent-logs:pi", want: ScopeRiskLow},
		{name: "agent logs future", item: "reads:agent-logs:cursor", want: ScopeRiskLow},
		{name: "pane screen tmux", item: "reads:pane-screen:tmux", want: ScopeRiskLow},
		{name: "pane screen zellij", item: "reads:pane-screen:zellij", want: ScopeRiskLow},
		{name: "env pi dir", item: "reads:env:PI_CODING_AGENT_DIR", want: ScopeRiskLow},
		{name: "env pi session dir", item: "reads:env:PI_CODING_AGENT_SESSION_DIR", want: ScopeRiskLow},
		{name: "env xdg data home", item: "reads:env:XDG_DATA_HOME", want: ScopeRiskLow},
		{name: "env openai base url", item: "reads:env:OPENAI_BASE_URL", want: ScopeRiskLow},

		// High risk: secret-looking env names (all patterns, case-insensitive).
		{name: "env token upper", item: "reads:env:ANTHROPIC_AUTH_TOKEN", want: ScopeRiskHigh},
		{name: "env token lower", item: "reads:env:my_token", want: ScopeRiskHigh},
		{name: "env api key", item: "reads:env:FOO_API_KEY", want: ScopeRiskHigh},
		{name: "env key mixed", item: "reads:env:sshKeyPath", want: ScopeRiskHigh},
		{name: "env passphrase", item: "reads:env:GPG_PASSPHRASE", want: ScopeRiskHigh},
		{name: "env private", item: "reads:env:SSH_PRIVATE_PATH", want: ScopeRiskHigh},
		{name: "env cert", item: "reads:env:CLIENT_CERT_FILE", want: ScopeRiskHigh},
		{name: "env secret", item: "reads:env:CLIENT_SECRET", want: ScopeRiskHigh},
		{name: "env password", item: "reads:env:DB_PASSWORD", want: ScopeRiskHigh},
		{name: "env passwd", item: "reads:env:USER_PASSWD", want: ScopeRiskHigh},
		{name: "env auth", item: "reads:env:CUSTOM_AUTH_HEADER", want: ScopeRiskHigh},
		{name: "env credential", item: "reads:env:GOOGLE_CREDENTIAL_FILE", want: ScopeRiskHigh},
		{name: "env cookie", item: "reads:env:HTTP_COOKIE", want: ScopeRiskHigh},
		{name: "env session id", item: "reads:env:CLAUDE_CODE_SESSION_ID", want: ScopeRiskHigh},
		{name: "env session id lower", item: "reads:env:app_session_id", want: ScopeRiskHigh},

		// High risk: malformed/empty suffixes.
		{name: "empty agent logs", item: "reads:agent-logs:", want: ScopeRiskHigh},
		{name: "empty pane screen", item: "reads:pane-screen:", want: ScopeRiskHigh},
		{name: "empty env", item: "reads:env:", want: ScopeRiskHigh},
		{name: "whitespace env", item: "reads:env:   ", want: ScopeRiskHigh},
		{name: "missing reads prefix", item: "agent-logs:pi", want: ScopeRiskHigh},
		{name: "empty item", item: "", want: ScopeRiskHigh},

		// High risk: other reads and non-read categories.
		{name: "reads proc", item: "reads:proc", want: ScopeRiskHigh},
		{name: "reads unknown category", item: "reads:fs:etc", want: ScopeRiskHigh},
		{name: "schema bump", item: "schema:2", want: ScopeRiskHigh},
		{name: "action", item: "actions:pane-input", want: ScopeRiskHigh},
		{name: "new action", item: "actions:exec-cmd", want: ScopeRiskHigh},
		{name: "write", item: "writes:claude-settings", want: ScopeRiskHigh},
		{name: "egress", item: "egress:internet", want: ScopeRiskHigh},
		{name: "budget rss", item: "budget:rss_mb", want: ScopeRiskHigh},
		{name: "budget disk", item: "budget:disk_mb", want: ScopeRiskHigh},
		{name: "budget log", item: "budget:log_mb", want: ScopeRiskHigh},
		{name: "optional", item: "optional:terminal.record", want: ScopeRiskHigh},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyScopeItem(tc.item); got != tc.want {
				t.Fatalf("ClassifyScopeItem(%q) = %q, want %q", tc.item, got, tc.want)
			}
		})
	}

	if AllScopeItemsLowRisk(nil) || AllScopeItemsLowRisk([]string{}) {
		t.Fatal("AllScopeItemsLowRisk on empty slice must be false")
	}
	if !AllScopeItemsLowRisk([]string{"reads:agent-logs:pi", "reads:env:PI_CODING_AGENT_DIR", "reads:env:PI_CODING_AGENT_SESSION_DIR"}) {
		t.Fatal("expected Pi low-risk additions to be all low risk")
	}
	if AllScopeItemsLowRisk([]string{"reads:agent-logs:pi", "reads:env:FOO_API_KEY"}) {
		t.Fatal("expected mixed low + secret env to be high risk")
	}
	if AllScopeItemsLowRisk([]string{"reads:agent-logs:pi", "actions:new-op"}) {
		t.Fatal("expected mixed low + action to be high risk")
	}
}

func TestExtendManifestWithLowRisk_UnionAndRollbackSafe(t *testing.T) {
	old := DefaultManifest()
	old.Budget = Budget{RSSMB: 60, DiskMB: 40, LogMB: 15}
	old.Reads = []string{ReadProc, ReadAgentLogsClaude, ReadAgentLogsCodex}

	// Newer actual manifest adds a low-risk read, drops codex logs, and lowers all budgets.
	actual := DefaultManifest()
	actual.Budget = Budget{RSSMB: 30, DiskMB: 20, LogMB: 5}
	actual.Reads = []string{ReadProc, ReadAgentLogsClaude, "agent-logs:newagent", "env:NEWAGENT_DIR"}

	next, added := ExtendManifestWithLowRisk(old, actual)
	wantAdded := []string{"reads:agent-logs:newagent", "reads:env:NEWAGENT_DIR"}
	if !reflect.DeepEqual(added, wantAdded) {
		t.Fatalf("added = %v, want %v", added, wantAdded)
	}
	if next.Budget != old.Budget {
		t.Fatalf("budgets lowered: got %+v, want %+v", next.Budget, old.Budget)
	}
	// Union must retain old reads (codex) AND include the newly added low-risk reads.
	if grewBack := ScopeGrew(next, old); len(grewBack) != 0 {
		t.Fatalf("rolling back from extended manifest to old produced unexpected growth: %v", grewBack)
	}
	if grewFwd := ScopeGrew(next, actual); len(grewFwd) != 0 {
		t.Fatalf("actual manifest still exceeds extended manifest: %v", grewFwd)
	}

	// High-risk addition must NEVER be extended.
	highRisk := actual
	highRisk.Writes = append(append([]string(nil), actual.Writes...), "other-file")
	unchanged, highAdded := ExtendManifestWithLowRisk(old, highRisk)
	if len(highAdded) != 0 {
		t.Fatalf("expected nil added for high-risk manifest, got %v", highAdded)
	}
	if !reflect.DeepEqual(unchanged, old) {
		t.Fatalf("expected old manifest unchanged on high-risk growth")
	}
}

func TestManifestSerializationStable(t *testing.T) {
	m1, err := MarshalManifest(DefaultManifest())
	if err != nil {
		t.Fatal(err)
	}
	m2, err := MarshalManifest(DefaultManifest())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m1, m2) {
		t.Fatalf("manifest JSON not stable:\n%s\nvs\n%s", m1, m2)
	}

	// Ensure nil slices serialize as [] rather than null.
	nilManifest := Manifest{Schema: 1}
	b, err := MarshalManifest(nilManifest)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "null") {
		t.Fatalf("nil slices serialized as null: %s", b)
	}

	// Check exact expected shape of DefaultManifest.
	const want = `{"schema":1,"reads":["proc","agent-logs:claude","agent-logs:codex","agent-logs:opencode","agent-logs:devin","agent-logs:agy","agent-logs:pi","opencode-service","pane-screen:tmux","pane-screen:herdr","codex-app-server","agy-acp","env:CLAUDE_CONFIG_DIR","env:CODEX_HOME","env:HERDR_PANE_ID","env:HERDR_SOCKET_PATH","env:TMUX","env:TMUX_PANE","env:CORRAL_PARENT_PANE","env:CORRAL_PARENT_TERM","env:CORRAL_PARENT_SESSION","env:CORRAL_SIDE_COPY","env:ANTHROPIC_BASE_URL","env:ANTHROPIC_AUTH_TOKEN","env:ANTHROPIC_API_KEY","env:CLAUDE_CODE_USE_BEDROCK","env:CLAUDE_CODE_USE_VERTEX","env:CLAUDE_AUTOCOMPACT_PCT_OVERRIDE","env:OPENAI_BASE_URL","env:XDG_DATA_HOME","env:XDG_STATE_HOME","env:PI_CODING_AGENT_DIR","env:PI_CODING_AGENT_SESSION_DIR"],"actions":["pane-input","answer-card"],"writes":["self"],"egress":["gateway","codex-app-server","opencode-local","agy-acp"],"budget":{"rss_mb":50,"disk_mb":30,"log_mb":10},"optional":[]}`
	if string(m1) != want {
		t.Fatalf("default manifest JSON:\ngot:  %s\nwant: %s", m1, want)
	}

	d1, err := ManifestSHA256(DefaultManifest())
	if err != nil {
		t.Fatal(err)
	}
	d2, err := ManifestSHA256(DefaultManifest())
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 || len(d1) != 64 {
		t.Fatalf("unexpected digest: %q vs %q", d1, d2)
	}
}

func TestReleaseComparisonAndProtocolRange(t *testing.T) {
	if CompareRelease(100, 200) != -1 {
		t.Fatal("100 < 200 should be -1")
	}
	if CompareRelease(200, 200) != 0 {
		t.Fatal("200 == 200 should be 0")
	}
	if CompareRelease(300, 200) != 1 {
		t.Fatal("300 > 200 should be 1")
	}

	if !ShouldUpgrade(100, 200) {
		t.Fatal("newer release should upgrade")
	}
	if ShouldUpgrade(200, 200) {
		t.Fatal("equal release must not upgrade")
	}
	if ShouldUpgrade(200, 100) {
		t.Fatal("older release must never downgrade")
	}
	if ShouldUpgrade(0, 0) {
		t.Fatal("dev 0 -> 0 must not upgrade")
	}
	if !ShouldUpgrade(0, 1) {
		t.Fatal("0 -> 1 should upgrade")
	}

	if v, err := ParseRelease("1760000000"); err != nil || v != 1760000000 {
		t.Fatalf("ParseRelease valid: %d, %v", v, err)
	}
	if v, err := ParseRelease(""); err != nil || v != 0 {
		t.Fatalf("ParseRelease empty: %d, %v", v, err)
	}
	if _, err := ParseRelease("-1"); err == nil {
		t.Fatal("ParseRelease negative should fail")
	}
	if _, err := ParseRelease("abc"); err == nil {
		t.Fatal("ParseRelease invalid should fail")
	}

	if !ProtocolInRange(1, 1, 1) || !ProtocolInRange(2, 1, 3) {
		t.Fatal("valid protocol in range rejected")
	}
	if ProtocolInRange(2, 1, 1) || ProtocolInRange(0, 1, 2) || ProtocolInRange(1, 2, 1) || ProtocolInRange(1, 0, 2) {
		t.Fatal("invalid protocol range accepted")
	}
}

func TestRenderReadmeContainsRequiredDetails(t *testing.T) {
	txt := RenderReadme(ReadmeData{
		Version:    "0.9.3",
		Release:    1760000000,
		Gateway:    "ssh.inner.example",
		EnabledBy:  "alice",
		EnabledAt:  "2026-11-27T10:00:00Z",
		MachineID:  "aabbccddeeff",
		LibDir:     "/home/alice/.local/lib/corral",
		StateDir:   "/home/alice/.local/state/corral/corrald/aabbccddeeff",
		SocketPath: "/home/alice/.local/state/corral/corrald/aabbccddeeff/corrald.sock",
	})
	for _, want := range []string{
		"0.9.3",
		"1760000000",
		"ssh.inner.example",
		"alice",
		"/home/alice/.local/lib/corral/corrald status",
		"/home/alice/.local/lib/corral/corrald stop",
		"/home/alice/.local/lib/corral/corrald uninstall",
		"CLAUDE_CONFIG_DIR",
		"CODEX_HOME",
		"10 分钟",
		"10 minutes",
		"5 MB",
		"code-server",
	} {
		if !strings.Contains(txt, want) {
			t.Errorf("README missing %q", want)
		}
	}
}

func TestRenderReadmeMarkdown(t *testing.T) {
	cases := []struct {
		name      string
		lang      string
		sizeMB    int
		wantAll   []string
		forbidAll []string
	}{
		{
			name:   "zh_default_no_placeholders",
			lang:   "zh-CN",
			sizeMB: 5,
			wantAll: []string{
				"### 读取什么",
				"### 做什么",
				"### 不做什么",
				"### 怎样卸载",
				"约 5 MB",
				"约 20 MB",
				"50 MB",
				"~/.local/lib/corral/corrald uninstall",
			},
			forbidAll: []string{
				"(未指定 / unspecified)",
				"<machine-id>",
				"### What it reads",
				"rm -rf",
			},
		},
		{
			name:   "en_single_language_size_aligned",
			lang:   "en-US",
			sizeMB: 8,
			wantAll: []string{
				"### What it reads",
				"### What it does",
				"### What it does not do",
				"### How to uninstall",
				"about 8 MB",
				"about 26 MB",
				"50 MB",
				"~/.local/lib/corral/corrald uninstall",
			},
			forbidAll: []string{
				"(未指定 / unspecified)",
				"<machine-id>",
				"### 读取什么",
				"rm -rf",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderReadmeMarkdown(ReadmeData{
				Version:         "0.9.3",
				Release:         1760000000,
				Gateway:         "gw.example",
				EstimatedSizeMB: tc.sizeMB,
			}, tc.lang)
			for _, w := range tc.wantAll {
				if !strings.Contains(got, w) {
					t.Errorf("markdown (%s) missing %q", tc.lang, w)
				}
			}
			for _, f := range tc.forbidAll {
				if strings.Contains(got, f) {
					t.Errorf("markdown (%s) must not contain %q", tc.lang, f)
				}
			}
		})
	}
}

func TestOpIDGenerateAndParse(t *testing.T) {
	now := time.Date(2026, 11, 27, 10, 0, 0, 123000000, time.UTC)
	id := NewOpID(now)
	ts, err := ParseOpID(id)
	if err != nil {
		t.Fatalf("ParseOpID(%q): %v", id, err)
	}
	if !ts.Equal(now) {
		t.Fatalf("parsed timestamp %v, want %v", ts, now)
	}

	for _, bad := range []string{"", "no-dash", "abc-12345678", "0-12345678", "-5-12345678", "1700000000000-ab", "1700000000000-bad/char"} {
		if _, err := ParseOpID(bad); err == nil {
			t.Errorf("ParseOpID(%q) unexpectedly succeeded", bad)
		}
	}
	if OpDedupWindow != 30*time.Minute {
		t.Fatalf("unexpected OpDedupWindow: %v", OpDedupWindow)
	}
}

func TestHelloFeaturesAndConditionalShutdownCompat(t *testing.T) {
	// 1. New daemon HelloResult advertises FeatureConditionalShutdown.
	newHello := HelloResult{
		Version:  "0.3.2",
		Release:  2000,
		Protocol: Protocol,
		Features: DefaultFeatures(),
	}
	b, err := json.Marshal(newHello)
	if err != nil {
		t.Fatalf("marshal new HelloResult: %v", err)
	}
	var decodedNew HelloResult
	if err := json.Unmarshal(b, &decodedNew); err != nil {
		t.Fatalf("unmarshal new HelloResult: %v", err)
	}
	if !decodedNew.HasFeature(FeatureConditionalShutdown) {
		t.Fatalf("new daemon HelloResult must advertise %q, got %v", FeatureConditionalShutdown, decodedNew.Features)
	}
	if !decodedNew.HasFeature(FeatureReplyOwnDraft) {
		t.Fatalf("new daemon HelloResult must advertise %q, got %v", FeatureReplyOwnDraft, decodedNew.Features)
	}
	if !decodedNew.HasFeature(FeatureAgySurveySteadyV1) {
		t.Fatalf("new daemon HelloResult must advertise %q, got %v", FeatureAgySurveySteadyV1, decodedNew.Features)
	}
	if !decodedNew.HasFeature(FeatureAgyAutocompleteCursorV1) {
		t.Fatalf("new daemon HelloResult must advertise %q, got %v", FeatureAgyAutocompleteCursorV1, decodedNew.Features)
	}

	// 2. Old daemon JSON without "features" field must decode cleanly and report false.
	oldJSON := `{"version":"0.3.1","release":1000,"protocol":1,"pid":4242}`
	var decodedOld HelloResult
	if err := json.Unmarshal([]byte(oldJSON), &decodedOld); err != nil {
		t.Fatalf("unmarshal old HelloResult: %v", err)
	}
	if decodedOld.HasFeature(FeatureConditionalShutdown) {
		t.Fatalf("old daemon without features field must report HasFeature(%q)=false", FeatureConditionalShutdown)
	}
	if decodedOld.HasFeature(FeatureReplyOwnDraft) {
		t.Fatalf("old daemon without features field must report HasFeature(%q)=false", FeatureReplyOwnDraft)
	}
	if decodedOld.HasFeature(FeatureAgySurveySteadyV1) {
		t.Fatalf("old daemon without features field must report HasFeature(%q)=false", FeatureAgySurveySteadyV1)
	}
	if decodedOld.HasFeature(FeatureAgyAutocompleteCursorV1) {
		t.Fatalf("old daemon without features field must report HasFeature(%q)=false", FeatureAgyAutocompleteCursorV1)
	}
	var nilHello *HelloResult
	if nilHello.HasFeature(FeatureConditionalShutdown) {
		t.Fatal("nil HelloResult must report HasFeature=false")
	}

	// 3. ShutdownParams / ShutdownResult conditional fields round-trip cleanly.
	sp := ShutdownParams{Reason: "admin_disabled", OnlyIfSoleGateway: "gw-a.local"}
	sb, err := json.Marshal(sp)
	if err != nil {
		t.Fatalf("marshal ShutdownParams: %v", err)
	}
	var spGot ShutdownParams
	if err := json.Unmarshal(sb, &spGot); err != nil {
		t.Fatalf("unmarshal ShutdownParams: %v", err)
	}
	if spGot != sp {
		t.Fatalf("ShutdownParams mismatch: got %+v, want %+v", spGot, sp)
	}

	sr := ShutdownResult{OK: false, OtherGateways: true}
	rb, err := json.Marshal(sr)
	if err != nil {
		t.Fatalf("marshal ShutdownResult: %v", err)
	}
	var srGot ShutdownResult
	if err := json.Unmarshal(rb, &srGot); err != nil {
		t.Fatalf("unmarshal ShutdownResult: %v", err)
	}
	if srGot != sr {
		t.Fatalf("ShutdownResult mismatch: got %+v, want %+v", srGot, sr)
	}
}

func TestHelloResultMachineIDForwardBackwardCompat(t *testing.T) {
	const mid = "0123456789abcdef0123456789abcdef"

	// 1. New daemon HelloResult includes machine_id when verified.
	newHello := HelloResult{
		Version:   "0.3.2",
		Release:   2000,
		Protocol:  Protocol,
		MachineID: mid,
	}
	b, err := json.Marshal(newHello)
	if err != nil {
		t.Fatalf("marshal HelloResult: %v", err)
	}
	if !strings.Contains(string(b), `"machine_id":"`+mid+`"`) {
		t.Fatalf("expected machine_id in JSON, got %s", string(b))
	}

	// 2. Old gateway struct without MachineID ignores the new field cleanly.
	var oldGatewayView struct {
		Version  string `json:"version"`
		Release  int64  `json:"release"`
		Protocol int    `json:"protocol"`
	}
	if err := json.Unmarshal(b, &oldGatewayView); err != nil {
		t.Fatalf("old gateway unmarshal failed: %v", err)
	}
	if oldGatewayView.Version != "0.3.2" || oldGatewayView.Release != 2000 || oldGatewayView.Protocol != Protocol {
		t.Fatalf("unexpected old gateway view: %+v", oldGatewayView)
	}

	// 3. New gateway unmarshaling legacy daemon payload (no machine_id) gets empty MachineID.
	legacyJSON := `{"version":"0.3.1","release":1000,"protocol":1,"pid":4242}`
	var decodedLegacy HelloResult
	if err := json.Unmarshal([]byte(legacyJSON), &decodedLegacy); err != nil {
		t.Fatalf("unmarshal legacy HelloResult: %v", err)
	}
	if decodedLegacy.MachineID != "" {
		t.Fatalf("expected empty MachineID for legacy daemon, got %q", decodedLegacy.MachineID)
	}

	// 4. Empty MachineID is omitted on marshal.
	emptyB, err := json.Marshal(HelloResult{Version: "0.3.2", Release: 2000, Protocol: Protocol})
	if err != nil {
		t.Fatalf("marshal empty MachineID: %v", err)
	}
	if strings.Contains(string(emptyB), "machine_id") {
		t.Fatalf("expected machine_id omitted when empty, got %s", string(emptyB))
	}
}

func TestHelloResultInstanceTokenForwardBackwardCompat(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// 1. New daemon HelloResult includes instance_token.
	newHello := HelloResult{
		Version:       "0.3.2",
		Release:       2000,
		Protocol:      Protocol,
		InstanceToken: tok,
	}
	b, err := json.Marshal(newHello)
	if err != nil {
		t.Fatalf("marshal HelloResult: %v", err)
	}
	if !strings.Contains(string(b), `"instance_token":"`+tok+`"`) {
		t.Fatalf("expected instance_token in JSON, got %s", string(b))
	}

	// 2. Old gateway struct without InstanceToken ignores the new field cleanly.
	var oldGatewayView struct {
		Version   string `json:"version"`
		Release   int64  `json:"release"`
		Protocol  int    `json:"protocol"`
		MachineID string `json:"machine_id,omitempty"`
	}
	if err := json.Unmarshal(b, &oldGatewayView); err != nil {
		t.Fatalf("old gateway unmarshal failed: %v", err)
	}
	if oldGatewayView.Version != "0.3.2" || oldGatewayView.Release != 2000 || oldGatewayView.Protocol != Protocol {
		t.Fatalf("unexpected old gateway view: %+v", oldGatewayView)
	}

	// 3. New gateway unmarshaling legacy daemon payload (no instance_token) gets empty InstanceToken.
	legacyJSON := `{"version":"0.3.1","release":1000,"protocol":1,"pid":4242,"machine_id":"0123456789abcdef0123456789abcdef"}`
	var decodedLegacy HelloResult
	if err := json.Unmarshal([]byte(legacyJSON), &decodedLegacy); err != nil {
		t.Fatalf("unmarshal legacy HelloResult: %v", err)
	}
	if decodedLegacy.InstanceToken != "" {
		t.Fatalf("expected empty InstanceToken for legacy daemon, got %q", decodedLegacy.InstanceToken)
	}

	// 4. Empty InstanceToken is omitted on marshal.
	emptyB, err := json.Marshal(HelloResult{Version: "0.3.2", Release: 2000, Protocol: Protocol})
	if err != nil {
		t.Fatalf("marshal empty InstanceToken: %v", err)
	}
	if strings.Contains(string(emptyB), "instance_token") {
		t.Fatalf("expected instance_token omitted when empty, got %s", string(emptyB))
	}
}
