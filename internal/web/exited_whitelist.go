package web

import (
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// wrapperBodyClass classifies the verified runtime executable form of a
// wrapper's direct child process (pivot-v7 §1, pivot-v8 §1, pivot-v9 §1).
//
// ONLY wrapperBodyNative qualifies for Path R exit-code adoption.
// Forwarding launchers (e.g. npm Codex) and all unknown/unverified forms
// ALWAYS degrade to "exited, exit code unknown" without alerting.
type wrapperBodyClass string

const (
	wrapperBodyUnknown  wrapperBodyClass = "unknown"
	wrapperBodyNative   wrapperBodyClass = "native"
	wrapperBodyLauncher wrapperBodyClass = "launcher"
)

type nativeBodyWhitelistEntry struct {
	Agent      string
	Install    string // "native_elf" | "node_in_process"
	MinVersion string
	MaxVersion string
	Match      func(exeReal string, cmdline []string) bool
}

var wrapperShellInterpreters = map[string]bool{
	"sh":      true,
	"dash":    true,
	"bash":    true,
	"zsh":     true,
	"fish":    true,
	"ash":     true,
	"ksh":     true,
	"mksh":    true,
	"csh":     true,
	"tcsh":    true,
	"busybox": true,
	"env":     true,
	"python":  true,
	"python3": true,
	"perl":    true,
	"ruby":    true,
}

func isNodeExe(exeReal string) bool {
	base := filepath.Base(exeReal)
	return base == "node" || base == "nodejs"
}

func isDisallowedShellExe(exeReal string) bool {
	base := strings.ToLower(filepath.Base(exeReal))
	if wrapperShellInterpreters[base] {
		return true
	}
	return strings.HasPrefix(base, "python3.")
}

func cleanSlashPath(p string) string {
	p = strings.TrimSpace(strings.TrimSuffix(p, " (deleted)"))
	if p == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(p))
}

// stripTrustedHomePrefix checks whether clean lies directly under a standard
// user home root (/home/<user>/..., /Users/<user>/..., or /root/...) and
// returns the home-relative path starting with "/". Rejects arbitrary prefixes
// such as /tmp/fake/.local/bin/... (Review P1-4).
func stripTrustedHomePrefix(p string) (string, bool) {
	clean := cleanSlashPath(p)
	if strings.HasPrefix(clean, "/root/") {
		return clean[len("/root"):], true
	}
	for _, root := range []string{"/home/", "/Users/"} {
		if !strings.HasPrefix(clean, root) {
			continue
		}
		rest := clean[len(root):]
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 {
			return "", false
		}
		user := rest[:slash]
		if user == "." || user == ".." {
			return "", false
		}
		return rest[slash:], true
	}
	return "", false
}

// isTrustedSystemOrHomeRoot rejects temporary/untrusted root prefixes like
// /tmp, /var/tmp, /dev/shm when checking system or user package trees.
func isTrustedSystemOrHomeRoot(p string) bool {
	clean := cleanSlashPath(p)
	if _, ok := stripTrustedHomePrefix(clean); ok {
		return true
	}
	return strings.HasPrefix(clean, "/usr/") || strings.HasPrefix(clean, "/opt/")
}

func isExactPath(p string, candidates ...string) bool {
	clean := cleanSlashPath(p)
	for _, c := range candidates {
		if clean == c {
			return true
		}
	}
	return false
}

func isTrustedHomeExact(p string, relCandidates ...string) bool {
	rel, ok := stripTrustedHomePrefix(p)
	if !ok {
		return false
	}
	for _, c := range relCandidates {
		if rel == c {
			return true
		}
	}
	return false
}

func isTrustedHomeUnderDir(p string, relDir string) bool {
	rel, ok := stripTrustedHomePrefix(p)
	if !ok || !strings.HasPrefix(relDir, "/") || !strings.HasSuffix(relDir, "/") {
		return false
	}
	return strings.HasPrefix(rel, relDir) && len(rel) > len(relDir)
}

// isTrustedHomeVersionsLeaf validates exact versioned installation leaf shapes
// under a trusted home versions/ directory:
//   - <relVersionsDir><ver>                (only when allowBareVer is true, e.g. claude/versions/2.1.76)
//   - <relVersionsDir><ver>/<binName>
//   - <relVersionsDir><ver>/bin/<binName>
//
// Extra intermediate segments such as versions/archive/versions/<ver>/<bin> are rejected.
func isTrustedHomeVersionsLeaf(p, relVersionsDir, binName string, allowBareVer bool) bool {
	rel, ok := stripTrustedHomePrefix(p)
	if !ok || !strings.HasPrefix(relVersionsDir, "/") || !strings.HasSuffix(relVersionsDir, "/") {
		return false
	}
	rest, ok := strings.CutPrefix(rel, relVersionsDir)
	if !ok || rest == "" {
		return false
	}
	parts := strings.Split(rest, "/")
	if _, _, _, semOK := parseSemverTriple(parts[0]); !semOK {
		return false
	}
	switch len(parts) {
	case 1:
		return allowBareVer
	case 2:
		return binName != "" && parts[1] == binName
	case 3:
		return binName != "" && parts[1] == "bin" && parts[2] == binName
	default:
		return false
	}
}

// hasPathDirSegments checks strict slash-delimited directory boundaries inside
// clean's directory portion (never matching a bare filename).
// Example: dirNeedle "/.local/share/claude/versions/" matches
// "/home/dev/.local/share/claude/versions/2.1.76" but NOT "/tmp/opencode".
func hasPathDirSegments(p string, dirNeedle string) bool {
	clean := cleanSlashPath(p)
	if clean == "" || !strings.HasPrefix(dirNeedle, "/") || !strings.HasSuffix(dirNeedle, "/") {
		return false
	}
	dir := filepath.ToSlash(filepath.Dir(clean))
	if !strings.HasSuffix(dir, "/") {
		dir += "/"
	}
	return strings.Contains(dir, dirNeedle)
}

// nodeFlagsWithArg are standard Node.js CLI options that consume the next argv
// element before the entrypoint script path.
var nodeFlagsWithArg = map[string]bool{
	"-r":                                  true,
	"--require":                           true,
	"--import":                            true,
	"--loader":                            true,
	"--experimental-loader":               true,
	"-C":                                  true,
	"--conditions":                        true,
	"--env-file":                          true,
	"--env-file-if-exists":                true,
	"--inspect":                           true,
	"--inspect-brk":                       true,
	"--inspect-port":                      true,
	"--max-old-space-size":                true,
	"--redirect-warnings":                 true,
	"--diagnostic-dir":                    true,
	"--cpu-prof-dir":                      true,
	"--heap-prof-dir":                     true,
	"--openssl-config":                    true,
	"--title":                             true,
	"--unhandled-rejections":              true,
	"--input-type":                        true,
	"--experimental-default-type":         true,
	"--experimental-specifier-resolution": true,
}

// nodeEntryScript parses a Node process's argv (`cmdline`) and returns ONLY the
// actual entrypoint script path passed to node, never scanning arguments after
// the entrypoint (P1-4). Returns "" for `-e`/`--eval`/`-p`/`--print`, REPL, or
// empty/incomplete cmdline (P0-1).
func nodeEntryScript(cmdline []string) string {
	_, entry := nodeEntryScriptIndex(cmdline)
	return entry
}

func nodeEntryScriptIndex(cmdline []string) (int, string) {
	if len(cmdline) < 2 {
		return -1, ""
	}
	for i := 1; i < len(cmdline); i++ {
		arg := cmdline[i]
		if arg == "" {
			continue
		}
		if arg == "--" {
			if i+1 < len(cmdline) {
				return i + 1, cleanSlashPath(cmdline[i+1])
			}
			return -1, ""
		}
		if arg == "-e" || arg == "--eval" || arg == "-p" || arg == "--print" {
			return -1, ""
		}
		if strings.HasPrefix(arg, "-") {
			if strings.Contains(arg, "=") {
				continue
			}
			if nodeFlagsWithArg[arg] {
				i++
			}
			continue
		}
		return i, cleanSlashPath(arg)
	}
	return -1, ""
}

// wrapperNativeWhitelist registers the verified native body forms for all five
// supported agents (pivot-v7 §1 & §3, pivot-v8 §1, pivot-v9 §1).
//
// Strict rules (P1-4):
//   - Directory boundaries are strictly slash-delimited (no bare substring match).
//   - Node entrypoints inspect ONLY nodeEntryScript(cmdline), never arbitrary args.
//   - New major versions outside [MinVersion, MaxVersion] or missing versions
//     ALWAYS default to wrapperBodyUnknown until verified and registered.
//   - Forwarding launchers (specifically Codex's npm launcher
//     `node .../@openai/codex/bin/codex.js`) are deliberately NOT whitelisted
//     and are explicitly classified as wrapperBodyLauncher.
var wrapperNativeWhitelist = []nativeBodyWhitelistEntry{
	{
		Agent:      "claude",
		Install:    "native_elf",
		MinVersion: "1.0.0",
		MaxVersion: "2.99.99",
		Match: func(exeReal string, _ []string) bool {
			if isNodeExe(exeReal) || isDisallowedShellExe(exeReal) {
				return false
			}
			return isTrustedHomeVersionsLeaf(exeReal, "/.local/share/claude/versions/", "claude", true) ||
				isTrustedHomeExact(exeReal, "/.local/bin/claude", "/.claude/local/claude") ||
				isExactPath(exeReal, "/usr/local/bin/claude", "/opt/homebrew/bin/claude", "/usr/bin/claude")
		},
	},
	{
		Agent:      "claude",
		Install:    "node_in_process",
		MinVersion: "1.0.0",
		MaxVersion: "2.99.99",
		Match: func(exeReal string, cmdline []string) bool {
			if !isNodeExe(exeReal) {
				return false
			}
			entry := nodeEntryScript(cmdline)
			if entry == "" || !isTrustedSystemOrHomeRoot(entry) {
				return false
			}
			return hasPathDirSegments(entry, "/node_modules/@anthropic-ai/claude-code/") &&
				(strings.HasSuffix(entry, "/@anthropic-ai/claude-code/cli.js") ||
					strings.HasSuffix(entry, "/@anthropic-ai/claude-code/bin/claude.js"))
		},
	},
	{
		Agent:      "codex",
		Install:    "native_elf",
		MinVersion: "0.1.0",
		MaxVersion: "0.999.999",
		Match: func(exeReal string, _ []string) bool {
			if isNodeExe(exeReal) || isDisallowedShellExe(exeReal) {
				return false
			}
			if filepath.Base(exeReal) != "codex" {
				return false
			}
			return (isTrustedSystemOrHomeRoot(exeReal) && hasPathDirSegments(exeReal, "/node_modules/@openai/codex/")) ||
				isTrustedHomeVersionsLeaf(exeReal, "/.local/share/codex/versions/", "codex", false) ||
				isTrustedHomeExact(exeReal, "/.local/bin/codex", "/.cargo/bin/codex") ||
				isExactPath(exeReal, "/usr/local/bin/codex", "/opt/homebrew/bin/codex", "/usr/bin/codex")
		},
	},
	{
		Agent:      "opencode",
		Install:    "native_elf",
		MinVersion: "0.1.0",
		MaxVersion: "2.99.99",
		Match: func(exeReal string, _ []string) bool {
			if isNodeExe(exeReal) || isDisallowedShellExe(exeReal) {
				return false
			}
			if filepath.Base(exeReal) != "opencode" {
				return false
			}
			return isTrustedHomeExact(exeReal, "/.opencode/bin/opencode", "/.local/bin/opencode") ||
				isTrustedHomeVersionsLeaf(exeReal, "/.local/share/opencode/versions/", "opencode", false) ||
				isExactPath(exeReal, "/usr/local/bin/opencode", "/opt/homebrew/bin/opencode", "/usr/bin/opencode")
		},
	},
	{
		Agent:      "devin",
		Install:    "native_elf",
		MinVersion: "0.1.0",
		MaxVersion: "2.99.99",
		Match: func(exeReal string, _ []string) bool {
			if isNodeExe(exeReal) || isDisallowedShellExe(exeReal) {
				return false
			}
			if filepath.Base(exeReal) != "devin" {
				return false
			}
			return isTrustedHomeUnderDir(exeReal, "/.local/share/devin/") ||
				isTrustedHomeExact(exeReal, "/.local/bin/devin") ||
				isExactPath(exeReal, "/usr/local/bin/devin", "/opt/homebrew/bin/devin", "/usr/bin/devin")
		},
	},
	{
		Agent:      "agy",
		Install:    "native_elf",
		MinVersion: "0.1.0",
		MaxVersion: "2.99.99",
		Match: func(exeReal string, _ []string) bool {
			if isNodeExe(exeReal) || isDisallowedShellExe(exeReal) {
				return false
			}
			base := filepath.Base(exeReal)
			if base != "agy" && base != "antigravity" {
				return false
			}
			return isTrustedHomeUnderDir(exeReal, "/.local/share/antigravity/") ||
				isTrustedHomeUnderDir(exeReal, "/.gemini/antigravity/") ||
				isTrustedHomeUnderDir(exeReal, "/.local/share/agy/versions/") ||
				isTrustedHomeExact(exeReal, "/.local/bin/agy", "/.local/bin/antigravity") ||
				strings.HasPrefix(cleanSlashPath(exeReal), "/opt/antigravity/") ||
				isExactPath(exeReal, "/usr/local/bin/agy", "/usr/local/bin/antigravity", "/opt/homebrew/bin/agy", "/usr/bin/agy")
		},
	},
}

// wrapperWhitelistTestDirs holds optional temp binary directories explicitly
// registered by unit/integration tests so test ELF fake agents inside t.TempDir()
// can exercise Path R without relaxing production path checks.
var (
	wrapperWhitelistTestMu   sync.RWMutex
	wrapperWhitelistTestDirs = map[string]bool{}
)

func registerWrapperWhitelistTestDir(dir string) func() {
	clean := cleanSlashPath(dir)
	if !strings.HasSuffix(clean, "/") {
		clean += "/"
	}
	wrapperWhitelistTestMu.Lock()
	wrapperWhitelistTestDirs[clean] = true
	wrapperWhitelistTestMu.Unlock()
	return func() {
		wrapperWhitelistTestMu.Lock()
		delete(wrapperWhitelistTestDirs, clean)
		wrapperWhitelistTestMu.Unlock()
	}
}

func isWrapperTestAllowedNative(agent, exeReal string) bool {
	if isNodeExe(exeReal) || isDisallowedShellExe(exeReal) {
		return false
	}
	clean := cleanSlashPath(exeReal)
	base := filepath.Base(clean)
	want := agent
	if agent == "agy" && base == "antigravity" {
		want = "antigravity"
	}
	if base != want {
		return false
	}
	wrapperWhitelistTestMu.RLock()
	defer wrapperWhitelistTestMu.RUnlock()
	for dir := range wrapperWhitelistTestDirs {
		if strings.HasPrefix(clean, dir) {
			return true
		}
	}
	return false
}

// isCodexNPMLauncher recognizes the Node forwarding launcher for Codex
// (`node .../@openai/codex/bin/codex.js`), which is always downgraded to
// wrapperBodyLauncher (unknown exit code, no alert) per pivot-v8 §1 & pivot-v9 §1.
func isCodexNPMLauncher(exeReal string, cmdline []string) bool {
	if !isNodeExe(exeReal) {
		return false
	}
	entry := nodeEntryScript(cmdline)
	if entry == "" {
		return false
	}
	return strings.HasSuffix(entry, "/@openai/codex/bin/codex.js") ||
		strings.HasSuffix(entry, "/codex/bin/codex.js")
}

// classifyWrapperChildBody determines whether a live child process observed via
// /proc/<child>/exe and /proc/<child>/cmdline is a verified native body, a
// known forwarding launcher, or an unknown/unverified form.
//
// Strict rules (pivot-v7 §1 & §3, pivot-v8 §1, pivot-v9 §1, Review P0-1 & P1-4):
//   - Incomplete probe (empty exeReal or empty cmdline) is ALWAYS unknown (never panics).
//   - Shell/script interpreters (sh, dash, bash, zsh, python, etc.) are ALWAYS unknown.
//   - npm Codex launcher is ALWAYS wrapperBodyLauncher (exit code unknown, never alerts).
//   - Version MUST be resolved (from caller, package.json probe, or path segments)
//     and MUST fall within [MinVersion, MaxVersion]; missing/unverified version is ALWAYS unknown.
func classifyWrapperChildBody(agent, exeReal string, cmdline []string, version string) wrapperBodyClass {
	exeReal = cleanSlashPath(exeReal)
	if exeReal == "" || !strings.HasPrefix(exeReal, "/") || len(cmdline) == 0 {
		return wrapperBodyUnknown
	}
	if isDisallowedShellExe(exeReal) {
		return wrapperBodyUnknown
	}
	if agent == "codex" && isCodexNPMLauncher(exeReal, cmdline) {
		return wrapperBodyLauncher
	}
	if version == "" {
		version = inferWrapperVersionFromPaths(exeReal, cmdline)
	}
	if isWrapperTestAllowedNative(agent, exeReal) {
		if version == "" || !wrapperVersionInRange(version, "0.1.0", "2.99.99") {
			return wrapperBodyUnknown
		}
		return wrapperBodyNative
	}
	for _, entry := range wrapperNativeWhitelist {
		if entry.Agent != agent {
			continue
		}
		if !entry.Match(exeReal, cmdline) {
			continue
		}
		if version == "" || !wrapperVersionInRange(version, entry.MinVersion, entry.MaxVersion) {
			return wrapperBodyUnknown
		}
		return wrapperBodyNative
	}
	return wrapperBodyUnknown
}

// verifyWrapperChildBodyWithMeta performs the full Path R classification
// cross-checking live /proc/<child> probe data against the preflight `.child`
// metadata (RealPath, Magic, Shebang) per Review P1-3 & P1-4.
func verifyWrapperChildBodyWithMeta(agent string, probe *wrapperChildLiveProbe, meta *wrapperChildMetaRecord) wrapperBodyClass {
	if probe == nil || meta == nil || len(probe.Cmdline) == 0 {
		return wrapperBodyUnknown
	}
	exeReal := cleanSlashPath(probe.ExeReal)
	metaReal := cleanSlashPath(meta.RealPath)
	metaResolved := cleanSlashPath(meta.Resolved)
	if exeReal == "" || metaReal == "" {
		return wrapperBodyUnknown
	}
	// Cross-check preflight file magic + realpath + shebang against live /proc/<child>.
	classifyCmd := probe.Cmdline
	magic := strings.ToLower(strings.TrimSpace(meta.Magic))
	switch {
	case magic == "7f454c46":
		// Native ELF binary: live /proc/<child>/exe must equal preflight realpath.
		if exeReal != metaReal {
			return wrapperBodyUnknown
		}
	case strings.HasPrefix(magic, "2321"):
		// Script with shebang: only Node entry scripts are eligible for whitelist classification
		// (Claude in-process cli.js -> native; Codex npm codex.js -> launcher).
		if !isNodeExe(exeReal) {
			return wrapperBodyUnknown
		}
		if !strings.Contains(strings.ToLower(meta.Shebang), "node") {
			return wrapperBodyUnknown
		}
		idx, entry := nodeEntryScriptIndex(probe.Cmdline)
		if entry == "" || (entry != metaReal && entry != metaResolved) {
			return wrapperBodyUnknown
		}
		// Normalize symlinked npm entrypoints (e.g. /usr/local/bin/codex ->
		// .../node_modules/@openai/codex/bin/codex.js) using the verified
		// preflight realpath before classifying.
		if metaReal != "" && idx > 0 && idx < len(probe.Cmdline) && entry != metaReal {
			classifyCmd = append([]string(nil), probe.Cmdline...)
			classifyCmd[idx] = metaReal
		}
	default:
		return wrapperBodyUnknown
	}
	ver := strings.TrimSpace(probe.PkgVersion)
	if ver == "" {
		ver = strings.TrimSpace(meta.Version)
	}
	if ver == "" {
		ver = inferWrapperVersionFromPaths(exeReal, classifyCmd)
	}
	if ver == "" && !isNodeExe(exeReal) {
		ver = inferWrapperVersionFromPath(metaReal)
	}
	return classifyWrapperChildBody(agent, exeReal, classifyCmd, ver)
}

// inferWrapperVersionFromPaths extracts a semver segment ONLY from a trusted
// versioned installation leaf (versions/<ver> or versions/<ver>/<bin> or
// versions/<ver>/bin/<bin>), never from arbitrary ancestor directories such as
// /tmp/v2.1.348/... or nvm's /versions/node/v22.x/... (Review P1-4).
func inferWrapperVersionFromPaths(exeReal string, cmdline []string) string {
	if isNodeExe(exeReal) {
		// Node scripts must supply their package.json version (probe.PkgVersion or
		// meta.Version); never infer agent version from Node's own install path.
		return ""
	}
	return inferWrapperVersionFromPath(exeReal)
}

// inferWrapperVersionFromPath accepts ONLY an explicit `versions/<semver>` leaf
// structure (`.../versions/<ver>`, `.../versions/<ver>/<bin>`, or
// `.../versions/<ver>/bin/<bin>`). Arbitrary ancestor directory versions (such
// as `/tmp/v2.1.348/fake/usr/bin/codex`) are strictly rejected (Review P1-4).
func inferWrapperVersionFromPath(p string) string {
	clean := cleanSlashPath(p)
	if clean == "" {
		return ""
	}
	segs := strings.Split(clean, "/")
	n := len(segs)
	// Candidate positions for <ver> immediately preceded by "versions":
	//   n-1: .../versions/<ver>              (e.g. ~/.local/share/claude/versions/2.1.76)
	//   n-2: .../versions/<ver>/<bin>        (e.g. ~/.local/share/codex/versions/0.118.0/codex)
	//   n-3: .../versions/<ver>/bin/<bin>    (when segs[n-2] == "bin")
	for _, idx := range []int{n - 1, n - 2, n - 3} {
		if idx < 2 {
			continue
		}
		if idx == n-3 && segs[n-2] != "bin" {
			continue
		}
		if segs[idx-1] != "versions" {
			continue
		}
		seg := segs[idx]
		if _, _, _, ok := parseSemverTriple(seg); ok {
			return strings.TrimPrefix(seg, "v")
		}
	}
	return ""
}

func parseSemverTriple(v string) (int, int, int, bool) {
	v = strings.TrimSpace(strings.TrimPrefix(v, "v"))
	if idx := strings.IndexAny(v, "-+ "); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	patch := 0
	var err3 error
	if len(parts) == 3 {
		patch, err3 = strconv.Atoi(parts[2])
	}
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || patch < 0 {
		return 0, 0, 0, false
	}
	return maj, min, patch, true
}

func compareSemverTriple(aMaj, aMin, aPatch, bMaj, bMin, bPatch int) int {
	if aMaj != bMaj {
		if aMaj < bMaj {
			return -1
		}
		return 1
	}
	if aMin != bMin {
		if aMin < bMin {
			return -1
		}
		return 1
	}
	if aPatch != bPatch {
		if aPatch < bPatch {
			return -1
		}
		return 1
	}
	return 0
}

func wrapperVersionInRange(ver, minVer, maxVer string) bool {
	vMaj, vMin, vPatch, ok := parseSemverTriple(ver)
	if !ok {
		return false
	}
	if minVer != "" {
		loMaj, loMin, loPatch, lok := parseSemverTriple(minVer)
		if lok && compareSemverTriple(vMaj, vMin, vPatch, loMaj, loMin, loPatch) < 0 {
			return false
		}
	}
	if maxVer != "" {
		hiMaj, hiMin, hiPatch, hok := parseSemverTriple(maxVer)
		if hok && compareSemverTriple(vMaj, vMin, vPatch, hiMaj, hiMin, hiPatch) > 0 {
			return false
		}
	}
	return true
}
