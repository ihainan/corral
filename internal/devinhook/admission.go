package devinhook

import (
	"regexp"
	"strings"
)

// Six per-capability admission items for Devin structured approval (v4 §3 二.9,
// v5 §2, task §4).
const (
	CapNativeID           = "native_id"
	CapStructuredApproval = "structured_approval"
	CapDeliveryAck        = "delivery_ack"
	CapExecutionResult    = "execution_result"
	CapRejectionAdoption  = "rejection_adoption"
	CapDecisionAdoption   = "decision_adoption"
)

// AllCapabilities enumerates all six tracked Devin approval capabilities in stable order.
var AllCapabilities = []string{
	CapNativeID,
	CapStructuredApproval,
	CapDeliveryAck,
	CapExecutionResult,
	CapRejectionAdoption,
	CapDecisionAdoption,
}

// ValidCapability reports whether name is one of the six defined Devin approval capabilities.
func ValidCapability(name string) bool {
	switch name {
	case CapNativeID, CapStructuredApproval, CapDeliveryAck, CapExecutionResult, CapRejectionAdoption, CapDecisionAdoption:
		return true
	default:
		return false
	}
}

// CapabilitySet holds the per-capability admission booleans for a Devin version.
type CapabilitySet struct {
	NativeID           bool `json:"native_id"`
	StructuredApproval bool `json:"structured_approval"`
	DeliveryAck        bool `json:"delivery_ack"`
	ExecutionResult    bool `json:"execution_result"`
	RejectionAdoption  bool `json:"rejection_adoption"`
	DecisionAdoption   bool `json:"decision_adoption"`
}

// BaselineWhitelistedVersion is the initial exact Devin CLI version whitelisted
// for structured web approval (subject to full acceptance & runtime checks).
const BaselineWhitelistedVersion = "3000.17.20"

// exactVersionWhitelist defines the exact Devin CLI versions admitted for
// structured approval and their verified baseline capability flags.
//
// Per v5 §2:
//   - Rejection adoption IS verified via request-scoped 128-bit marker in
//     sessions.db message_nodes (role=tool, "Tool execution was rejected: ...").
//   - Allow decision adoption is NOT claimed in v1 (cannot distinguish Corral's
//     approve from another hook's approve), so DecisionAdoption defaults to false.
//   - Unlisted versions are NEVER admitted automatically (probe results can only
//     degrade/disable capabilities, never open new versions).
var exactVersionWhitelist = map[string]CapabilitySet{
	BaselineWhitelistedVersion: {
		NativeID:           true,
		StructuredApproval: true,
		DeliveryAck:        true,
		ExecutionResult:    true,
		RejectionAdoption:  true,
		DecisionAdoption:   false,
	},
}

// devinVersionTokenRE matches a complete semantic/dotted version token preserving
// all extra numeric segments (e.g. 3000.17.20.1), prerelease (-rc1), and build
// metadata (+build) so unwhitelisted variants are NEVER truncated into "3000.17.20" (P2-10).
var devinVersionTokenRE = regexp.MustCompile(`^\d+\.\d+\.\d+(?:\.\d+)*(?:-[A-Za-z0-9._-]+)?(?:\+[A-Za-z0-9._-]+)?$`)

// ParseVersion extracts the complete Devin version token from `devin --version`
// output (e.g. "devin 3000.17.20 (abc123)" -> "3000.17.20",
// "devin 3000.17.20.1" -> "3000.17.20.1", "3000.17.20+build" -> "3000.17.20+build").
func ParseVersion(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, field := range strings.Fields(s) {
		tok := strings.Trim(field, "()[]{},;:\"'")
		if len(tok) > 1 && (tok[0] == 'v' || tok[0] == 'V') && tok[1] >= '0' && tok[1] <= '9' {
			tok = tok[1:]
		}
		if devinVersionTokenRE.MatchString(tok) {
			return tok
		}
	}
	return ""
}

// WhitelistedVersions returns all exact Devin versions currently in the baseline whitelist.
func WhitelistedVersions() []string {
	out := make([]string, 0, len(exactVersionWhitelist))
	for v := range exactVersionWhitelist {
		out = append(out, v)
	}
	return out
}

// IsVersionWhitelisted reports whether version is in the exact baseline whitelist.
func IsVersionWhitelisted(version string) bool {
	_, ok := exactVersionWhitelist[strings.TrimSpace(version)]
	return ok
}

// EffectiveCapabilities computes the effective capability set for version after
// applying any persisted degradation overrides (degradations can ONLY turn
// capabilities OFF, never enable a capability or admit an unwhitelisted version).
func EffectiveCapabilities(version string, disabledCaps map[string]bool) (caps CapabilitySet, whitelisted bool) {
	base, ok := exactVersionWhitelist[strings.TrimSpace(version)]
	if !ok {
		return CapabilitySet{}, false
	}
	if disabledCaps[CapNativeID] {
		base.NativeID = false
	}
	if disabledCaps[CapStructuredApproval] {
		base.StructuredApproval = false
	}
	if disabledCaps[CapDeliveryAck] {
		base.DeliveryAck = false
	}
	if disabledCaps[CapExecutionResult] {
		base.ExecutionResult = false
	}
	if disabledCaps[CapRejectionAdoption] {
		base.RejectionAdoption = false
	}
	if disabledCaps[CapDecisionAdoption] {
		base.DecisionAdoption = false
	}
	return base, true
}

// CanTakeOverStructuredApproval reports whether the effective capability set
// permits Corral to hold and answer Devin PermissionRequest hooks in the web UI.
func (c CapabilitySet) CanTakeOverStructuredApproval() bool {
	return c.NativeID && c.StructuredApproval && c.DeliveryAck
}

// AdmissionInput aggregates all runtime checks for Devin structured approval on a host.
type AdmissionInput struct {
	HostEnabled      bool
	HookInstalled    bool
	CorraldSupported bool
	DevinVersion     string
	DisabledCaps     map[string]bool
	OtherPermHooks   bool
	CircuitBroken    bool
	AcceptanceOpen   bool // gate ensuring BaselineWhitelistedVersion is only open when acceptance gate permits
}

// AdmissionDecision is the runtime admission verdict for Devin structured approval.
type AdmissionDecision struct {
	Allowed        bool          `json:"allowed"`
	AllowPermitted bool          `json:"allow_permitted"` // false when other rewriting PermissionRequest hooks exist (v4 二.7)
	Reason         string        `json:"reason,omitempty"`
	Whitelisted    bool          `json:"whitelisted"`
	Capabilities   CapabilitySet `json:"capabilities"`
}

// EvaluateAdmission computes whether Devin structured approval is active for a host.
func EvaluateAdmission(in AdmissionInput) AdmissionDecision {
	caps, whitelisted := EffectiveCapabilities(in.DevinVersion, in.DisabledCaps)
	dec := AdmissionDecision{
		Whitelisted:  whitelisted,
		Capabilities: caps,
	}
	switch {
	case !in.HostEnabled:
		dec.Reason = "host_disabled"
		return dec
	case !in.HookInstalled:
		dec.Reason = "hook_not_installed"
		return dec
	case !in.CorraldSupported:
		dec.Reason = "corrald_unsupported"
		return dec
	case in.CircuitBroken:
		dec.Reason = "circuit_broken"
		return dec
	case !in.AcceptanceOpen:
		dec.Reason = "acceptance_pending"
		return dec
	case !whitelisted:
		if strings.TrimSpace(in.DevinVersion) == "" {
			dec.Reason = "version_unknown"
		} else {
			dec.Reason = "version_not_whitelisted"
		}
		return dec
	case !caps.CanTakeOverStructuredApproval():
		dec.Reason = "capability_degraded"
		return dec
	}
	dec.Allowed = true
	// v4 二.7: When other potentially input-rewriting PermissionRequest hooks
	// exist alongside Corral, do not open web "Allow" (deny/release only, or A+).
	dec.AllowPermitted = !in.OtherPermHooks
	if in.OtherPermHooks {
		dec.Reason = "other_permission_hooks"
	}
	return dec
}
