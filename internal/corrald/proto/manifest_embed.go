package proto

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// embeddedDefaultManifestRecord is compiled into every corrald binary's read-only
// data segment so build tooling (`corrald manifest --bind-dir`) and the gateway
// (`gw.LoadDist`) can inspect each architecture binary's own declared manifest
// without executing foreign-architecture binaries.
//
// TestEmbeddedManifestRecordMatchesDefaultManifest enforces that this constant
// stays byte-for-byte identical to MarshalManifest(DefaultManifest()).
const embeddedDefaultManifestRecord = "CORRALD_EMBEDDED_MANIFEST_V1:" +
	`{"schema":1,"reads":["proc","agent-logs:claude","agent-logs:codex","agent-logs:opencode","agent-logs:devin","agent-logs:agy","agent-logs:pi","opencode-service","pane-screen:tmux","pane-screen:herdr","codex-app-server","agy-acp","env:CLAUDE_CONFIG_DIR","env:CODEX_HOME","env:HERDR_PANE_ID","env:HERDR_SOCKET_PATH","env:TMUX","env:TMUX_PANE","env:CORRAL_PARENT_PANE","env:CORRAL_PARENT_TERM","env:CORRAL_PARENT_SESSION","env:CORRAL_SIDE_COPY","env:ANTHROPIC_BASE_URL","env:ANTHROPIC_AUTH_TOKEN","env:ANTHROPIC_API_KEY","env:CLAUDE_CODE_USE_BEDROCK","env:CLAUDE_CODE_USE_VERTEX","env:CLAUDE_AUTOCOMPACT_PCT_OVERRIDE","env:OPENAI_BASE_URL","env:XDG_DATA_HOME","env:XDG_STATE_HOME","env:PI_CODING_AGENT_DIR","env:PI_CODING_AGENT_SESSION_DIR"],"actions":["pane-input","answer-card"],"writes":["self"],"egress":["gateway","codex-app-server","opencode-local","agy-acp"],"budget":{"rss_mb":50,"disk_mb":30,"log_mb":10},"optional":[]}` +
	":END_CORRALD_EMBEDDED_MANIFEST_V1"

// embeddedDefaultManifestVar holds the compiled-in canonical manifest record in
// a package-level variable (not just a folded constant) so referencing it at
// runtime via EmbeddedManifestRecord guarantees the Go linker retains the exact
// record bytes in every architecture's corrald binary even with -ldflags "-s -w".
var embeddedDefaultManifestVar = embeddedDefaultManifestRecord

// EmbeddedManifestRecord returns the compiled-in canonical manifest record.
// Callers in cmd/corrald reference this symbol at runtime so the linker
// preserves it in every architecture's binary.
//
//go:noinline
func EmbeddedManifestRecord() string {
	return embeddedDefaultManifestVar
}

// IsELFFile reports whether the file at path begins with the 4-byte ELF magic.
func IsELFFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [4]byte
	n, err := io.ReadFull(f, hdr[:])
	return err == nil && n == 4 && hdr[0] == 0x7f && hdr[1] == 'E' && hdr[2] == 'L' && hdr[3] == 'F'
}

// ExtractEmbeddedManifest scans binPath for a single embedded canonical
// manifest record written by corrald builds. Returns (manifest, true, nil) when
// found and valid, (zero, false, nil) when absent, or an error when malformed
// or ambiguous (multiple distinct records).
func ExtractEmbeddedManifest(binPath string) (Manifest, bool, error) {
	// Build markers dynamically at runtime (not constant-folded) so this
	// function's compiled code never creates a second copy of the marker
	// sequence in .rodata.
	startMarker := bytes.Join([][]byte{[]byte("CORRALD_EMBEDDED"), []byte("MANIFEST_V1:")}, []byte("_"))
	endMarker := bytes.Join([][]byte{[]byte(":END_CORRALD_EMBEDDED"), []byte("MANIFEST_V1")}, []byte("_"))

	data, err := os.ReadFile(binPath)
	if err != nil {
		return Manifest{}, false, err
	}
	var (
		found    bool
		got      Manifest
		gotHash  string
		searchAt int
	)
	for searchAt < len(data) {
		idx := bytes.Index(data[searchAt:], startMarker)
		if idx < 0 {
			break
		}
		payloadStart := searchAt + idx + len(startMarker)
		endRel := bytes.Index(data[payloadStart:], endMarker)
		if endRel < 0 {
			return Manifest{}, false, fmt.Errorf("truncated embedded manifest marker in %s", binPath)
		}
		if endRel > 64*1024 {
			return Manifest{}, false, fmt.Errorf("oversized embedded manifest marker in %s", binPath)
		}
		raw := data[payloadStart : payloadStart+endRel]
		var mf Manifest
		if err := json.Unmarshal(raw, &mf); err != nil {
			return Manifest{}, false, fmt.Errorf("parse embedded manifest in %s: %w", binPath, err)
		}
		if mf.Schema <= 0 {
			return Manifest{}, false, fmt.Errorf("invalid embedded manifest schema %d in %s", mf.Schema, binPath)
		}
		mh, err := ManifestSHA256(mf)
		if err != nil {
			return Manifest{}, false, err
		}
		if found && mh != gotHash {
			return Manifest{}, false, fmt.Errorf("conflicting embedded manifest markers in %s", binPath)
		}
		got = mf
		gotHash = mh
		found = true
		searchAt = payloadStart + endRel + len(endMarker)
	}
	return got, found, nil
}
