package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ManifestSchema is the current schema version of Manifest.
const ManifestSchema = 1

// Declared capability category constants. Stage 1 agent readers (T3) reference
// these constants so the declared manifest stays in sync with host reads.
const (
	ReadProc              = "proc"
	ReadAgentLogsClaude   = "agent-logs:claude"
	ReadAgentLogsCodex    = "agent-logs:codex"
	ReadAgentLogsOpenCode = "agent-logs:opencode"
	ReadAgentLogsDevin    = "agent-logs:devin"
	ReadAgentLogsAgy      = "agent-logs:agy"
	ReadAgentLogsPi       = "agent-logs:pi"
	ReadOpenCodeService   = "opencode-service"
	ReadPaneScreenTmux    = "pane-screen:tmux"
	ReadPaneScreenHerdr   = "pane-screen:herdr"
	ReadCodexAppServer    = "codex-app-server"
	ReadAgyACP            = "agy-acp"

	// Declared environment variable reads. Only these variables are inspected
	// from target /proc/<pid>/environ (and /proc/self/environ where needed);
	// secret values (such as API keys / auth tokens) are checked for non-empty
	// presence only and never leave the host.
	ReadEnvClaudeConfigDir              = "env:CLAUDE_CONFIG_DIR"
	ReadEnvCodexHome                    = "env:CODEX_HOME"
	ReadEnvHerdrPaneID                  = "env:HERDR_PANE_ID"
	ReadEnvHerdrSocketPath              = "env:HERDR_SOCKET_PATH"
	ReadEnvTmux                         = "env:TMUX"
	ReadEnvTmuxPane                     = "env:TMUX_PANE"
	ReadEnvCorralParentPane             = "env:CORRAL_PARENT_PANE"
	ReadEnvCorralParentTerm             = "env:CORRAL_PARENT_TERM"
	ReadEnvCorralParentSession          = "env:CORRAL_PARENT_SESSION"
	ReadEnvCorralSideCopy               = "env:CORRAL_SIDE_COPY"
	ReadEnvAnthropicBaseURL             = "env:ANTHROPIC_BASE_URL"
	ReadEnvAnthropicAuthToken           = "env:ANTHROPIC_AUTH_TOKEN"
	ReadEnvAnthropicAPIKey              = "env:ANTHROPIC_API_KEY"
	ReadEnvClaudeCodeUseBedrock         = "env:CLAUDE_CODE_USE_BEDROCK"
	ReadEnvClaudeCodeUseVertex          = "env:CLAUDE_CODE_USE_VERTEX"
	ReadEnvClaudeAutoCompactPctOverride = "env:CLAUDE_AUTOCOMPACT_PCT_OVERRIDE"
	ReadEnvOpenAIBaseURL                = "env:OPENAI_BASE_URL"
	ReadEnvXDGDataHome                  = "env:XDG_DATA_HOME"
	ReadEnvXDGStateHome                 = "env:XDG_STATE_HOME"
	ReadEnvPiCodingAgentDir             = "env:PI_CODING_AGENT_DIR"
	ReadEnvPiCodingAgentSessionDir      = "env:PI_CODING_AGENT_SESSION_DIR"

	ActionPaneInput  = "pane-input"
	ActionAnswerCard = "answer-card"

	WriteSelf = "self"

	EgressGateway        = "gateway"
	EgressCodexAppServer = "codex-app-server"
	EgressOpenCodeLocal  = "opencode-local"
	EgressAgyACP         = "agy-acp"
)

// Budget declares the upper resource envelope promised by a corrald build.
type Budget struct {
	RSSMB  int `json:"rss_mb"`
	DiskMB int `json:"disk_mb"`
	LogMB  int `json:"log_mb"`
}

// Manifest declares what a corrald binary reads, acts on, writes, where it
// sends data, its resource budget, and optional capabilities.
type Manifest struct {
	Schema   int      `json:"schema"`
	Reads    []string `json:"reads"`
	Actions  []string `json:"actions"`
	Writes   []string `json:"writes"`
	Egress   []string `json:"egress"`
	Budget   Budget   `json:"budget"`
	Optional []string `json:"optional"`
}

// DefaultManifest returns the stage 1 capability declaration compiled into
// corrald. Returned slices are freshly allocated copies.
func DefaultManifest() Manifest {
	return Manifest{
		Schema: ManifestSchema,
		Reads: []string{
			ReadProc,
			ReadAgentLogsClaude,
			ReadAgentLogsCodex,
			ReadAgentLogsOpenCode,
			ReadAgentLogsDevin,
			ReadAgentLogsAgy,
			ReadAgentLogsPi,
			ReadOpenCodeService,
			ReadPaneScreenTmux,
			ReadPaneScreenHerdr,
			ReadCodexAppServer,
			ReadAgyACP,
			ReadEnvClaudeConfigDir,
			ReadEnvCodexHome,
			ReadEnvHerdrPaneID,
			ReadEnvHerdrSocketPath,
			ReadEnvTmux,
			ReadEnvTmuxPane,
			ReadEnvCorralParentPane,
			ReadEnvCorralParentTerm,
			ReadEnvCorralParentSession,
			ReadEnvCorralSideCopy,
			ReadEnvAnthropicBaseURL,
			ReadEnvAnthropicAuthToken,
			ReadEnvAnthropicAPIKey,
			ReadEnvClaudeCodeUseBedrock,
			ReadEnvClaudeCodeUseVertex,
			ReadEnvClaudeAutoCompactPctOverride,
			ReadEnvOpenAIBaseURL,
			ReadEnvXDGDataHome,
			ReadEnvXDGStateHome,
			ReadEnvPiCodingAgentDir,
			ReadEnvPiCodingAgentSessionDir,
		},
		Actions: []string{
			ActionPaneInput,
			ActionAnswerCard,
		},
		Writes: []string{
			WriteSelf,
		},
		Egress: []string{
			EgressGateway,
			EgressCodexAppServer,
			EgressOpenCodeLocal,
			EgressAgyACP,
		},
		Budget: Budget{
			RSSMB:  50,
			DiskMB: 30,
			LogMB:  10,
		},
		Optional: []string{},
	}
}

// IsDeclaredRead reports whether category is present in DefaultManifest().Reads.
func IsDeclaredRead(category string) bool {
	for _, r := range DefaultManifest().Reads {
		if r == category {
			return true
		}
	}
	return false
}

// IsDeclaredAction reports whether category is present in DefaultManifest().Actions.
func IsDeclaredAction(category string) bool {
	for _, a := range DefaultManifest().Actions {
		if a == category {
			return true
		}
	}
	return false
}

// IsDeclaredEgress reports whether category is present in DefaultManifest().Egress.
func IsDeclaredEgress(category string) bool {
	for _, e := range DefaultManifest().Egress {
		if e == category {
			return true
		}
	}
	return false
}

// MarshalManifest encodes m as canonical UTF-8 JSON with non-nil slices so the
// output is deterministic across runs.
func MarshalManifest(m Manifest) ([]byte, error) {
	norm := Manifest{
		Schema:   m.Schema,
		Reads:    nonNilSlice(m.Reads),
		Actions:  nonNilSlice(m.Actions),
		Writes:   nonNilSlice(m.Writes),
		Egress:   nonNilSlice(m.Egress),
		Budget:   m.Budget,
		Optional: nonNilSlice(m.Optional),
	}
	return json.Marshal(norm)
}

// ManifestSHA256 returns the lowercase hex SHA-256 digest of the canonical JSON
// encoding of m.
func ManifestSHA256(m Manifest) (string, error) {
	b, err := MarshalManifest(m)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// ScopeGrew compares old and next manifests and returns every item where the
// newer release expands privileges, egress, resource budget, optional
// capabilities, or manifest schema.
//
// An empty return slice means the update stays within the previously consented
// scope and may proceed automatically. Ordering changes and scope reductions
// are not treated as growth.
func ScopeGrew(old, next Manifest) []string {
	var added []string

	if old.Schema > 0 && next.Schema > old.Schema {
		added = append(added, fmt.Sprintf("schema:%d", next.Schema))
	}
	added = append(added, diffAdded("reads", old.Reads, next.Reads)...)
	added = append(added, diffAdded("actions", old.Actions, next.Actions)...)
	added = append(added, diffAdded("writes", old.Writes, next.Writes)...)
	added = append(added, diffAdded("egress", old.Egress, next.Egress)...)

	if next.Budget.RSSMB > old.Budget.RSSMB {
		added = append(added, "budget:rss_mb")
	}
	if next.Budget.DiskMB > old.Budget.DiskMB {
		added = append(added, "budget:disk_mb")
	}
	if next.Budget.LogMB > old.Budget.LogMB {
		added = append(added, "budget:log_mb")
	}

	added = append(added, diffAdded("optional", old.Optional, next.Optional)...)
	return added
}

// ScopeRisk classifies the risk level of a single scope addition string
// returned by ScopeGrew.
type ScopeRisk string

const (
	ScopeRiskLow  ScopeRisk = "low"
	ScopeRiskHigh ScopeRisk = "high"
)

var secretEnvNameTokens = []string{
	"TOKEN",
	"KEY",
	"SECRET",
	"PASS", // PASSWORD, PASSWD, PASSPHRASE, FOO_PASS
	"PRIVATE",
	"CERT",
	"AUTH",
	"CREDENTIAL",
	"COOKIE",
	"SESSION_ID",
}

// ClassifyScopeItem classifies an added scope item (as returned by ScopeGrew)
// as ScopeRiskLow or ScopeRiskHigh.
//
// Low risk (eligible for automatic update with user notification):
//   - "reads:agent-logs:<agent>" (non-empty <agent>)
//   - "reads:pane-screen:<kind>" (non-empty <kind>)
//   - "reads:env:<NAME>" (non-empty <NAME>) unless NAME contains any
//     secret-looking substring (TOKEN, KEY, SECRET, PASS, PRIVATE, CERT, AUTH,
//     CREDENTIAL, COOKIE, SESSION_ID, case-insensitive).
//
// High risk (requires explicit user consent): everything else, including schema
// bumps, actions, writes, egress, budget increases, optional items, other reads
// (such as "reads:proc"), and secret-looking env names.
func ClassifyScopeItem(item string) ScopeRisk {
	if agent, ok := strings.CutPrefix(item, "reads:agent-logs:"); ok {
		if strings.TrimSpace(agent) != "" {
			return ScopeRiskLow
		}
		return ScopeRiskHigh
	}
	if kind, ok := strings.CutPrefix(item, "reads:pane-screen:"); ok {
		if strings.TrimSpace(kind) != "" {
			return ScopeRiskLow
		}
		return ScopeRiskHigh
	}
	if name, ok := strings.CutPrefix(item, "reads:env:"); ok {
		name = strings.TrimSpace(name)
		if name == "" {
			return ScopeRiskHigh
		}
		upper := strings.ToUpper(name)
		for _, tok := range secretEnvNameTokens {
			if strings.Contains(upper, tok) {
				return ScopeRiskHigh
			}
		}
		return ScopeRiskLow
	}
	return ScopeRiskHigh
}

// AllScopeItemsLowRisk reports whether added is non-empty and every item in
// added is classified as ScopeRiskLow.
func AllScopeItemsLowRisk(added []string) bool {
	if len(added) == 0 {
		return false
	}
	for _, item := range added {
		if ClassifyScopeItem(item) != ScopeRiskLow {
			return false
		}
	}
	return true
}

// ExtendManifestWithLowRisk returns the union of old and the low-risk read
// items present in actual that are not already in old, along with the sorted
// list of actually added scope item strings (as returned by ScopeGrew).
//
// It only extends when ScopeGrew(old, actual) is non-empty and every added
// item is ScopeRiskLow. It never adds high-risk items, never removes
// previously consented items, and never lowers Schema or Budget fields (so
// crash rollbacks to an earlier version remain within consented scope).
func ExtendManifestWithLowRisk(old, actual Manifest) (Manifest, []string) {
	added := ScopeGrew(old, actual)
	if !AllScopeItemsLowRisk(added) {
		return old, nil
	}
	next := Manifest{
		Schema:   old.Schema,
		Reads:    nonNilSlice(old.Reads),
		Actions:  nonNilSlice(old.Actions),
		Writes:   nonNilSlice(old.Writes),
		Egress:   nonNilSlice(old.Egress),
		Budget:   old.Budget,
		Optional: nonNilSlice(old.Optional),
	}
	seenReads := make(map[string]struct{}, len(next.Reads))
	for _, r := range next.Reads {
		seenReads[r] = struct{}{}
	}
	for _, item := range added {
		raw, ok := strings.CutPrefix(item, "reads:")
		if !ok || raw == "" {
			continue
		}
		if _, dup := seenReads[raw]; dup {
			continue
		}
		seenReads[raw] = struct{}{}
		next.Reads = append(next.Reads, raw)
	}
	return next, added
}

func diffAdded(prefix string, oldItems, nextItems []string) []string {
	existing := make(map[string]struct{}, len(oldItems))
	for _, item := range oldItems {
		existing[item] = struct{}{}
	}
	seen := make(map[string]struct{})
	var out []string
	for _, item := range nextItems {
		if _, ok := existing[item]; ok {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, prefix+":"+item)
	}
	sort.Strings(out)
	return out
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	cp := make([]string, len(s))
	copy(cp, s)
	return cp
}
