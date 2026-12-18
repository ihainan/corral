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

func hasPathSuffix(p string, suffixes ...string) bool {
	clean := cleanSlashPath(p)
	for _, s := range suffixes {
		if strings.HasSuffix(clean, s) {
			return true
		}
	}
	return false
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
	if len(cmdline) < 2 {
		return ""
	}
	for i := 1; i < len(cmdline); i++ {
		arg := cmdline[i]
		if arg == "" {
			continue
		}
		if arg == "--" {
			if i+1 < len(cmdline) {
				return cleanSlashPath(cmdline[i+1])
			}
			return ""
		}
		if arg == "-e" || arg == "--eval" || arg == "-p" || arg == "--print" {
			return ""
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
		return cleanSlashPath(arg)
	}
	return ""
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
			return hasPathDirSegments(exeReal, "/.local/share/claude/versions/") ||
				hasPathDirSegments(exeReal, "/claude/versions/") ||
				hasPathSuffix(exeReal,
					"/.local/bin/claude",
					"/.claude/local/claude",
					"/usr/local/bin/claude",
					"/opt/homebrew/bin/claude",
					"/usr/bin/claude",
				)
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
			if entry == "" {
				return false
			}
			return strings.HasSuffix(entry, "/@anthropic-ai/claude-code/cli.js") ||
				strings.HasSuffix(entry, "/@anthropic-ai/claude-code/bin/claude.js")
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
			return hasPathDirSegments(exeReal, "/@openai/codex/") ||
				hasPathDirSegments(exeReal, "/codex/versions/") ||
				hasPathSuffix(exeReal,
					"/.local/bin/codex",
					"/.cargo/bin/codex",
					"/usr/local/bin/codex",
					"/opt/homebrew/bin/codex",
					"/usr/bin/codex",
				)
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
			return hasPathDirSegments(exeReal, "/.opencode/bin/") ||
				hasPathDirSegments(exeReal, "/.local/share/opencode/versions/") ||
				hasPathDirSegments(exeReal, "/opencode/versions/") ||
				hasPathSuffix(exeReal,
					"/.opencode/bin/opencode",
					"/.local/bin/opencode",
					"/usr/local/bin/opencode",
					"/opt/homebrew/bin/opencode",
					"/usr/bin/opencode",
				)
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
			return hasPathDirSegments(exeReal, "/.local/share/devin/") ||
				hasPathDirSegments(exeReal, "/devin/versions/") ||
				hasPathSuffix(exeReal,
					"/.local/bin/devin",
					"/usr/local/bin/devin",
					"/opt/homebrew/bin/devin",
					"/usr/bin/devin",
				)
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
			return hasPathDirSegments(exeReal, "/antigravity/") ||
				hasPathDirSegments(exeReal, "/agy/versions/") ||
				hasPathSuffix(exeReal,
					"/.local/bin/agy",
					"/.local/bin/antigravity",
					"/usr/local/bin/agy",
					"/usr/local/bin/antigravity",
					"/opt/homebrew/bin/agy",
					"/usr/bin/agy",
				)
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
		entry := nodeEntryScript(probe.Cmdline)
		if entry == "" || (entry != metaReal && entry != metaResolved) {
			return wrapperBodyUnknown
		}
	default:
		return wrapperBodyUnknown
	}
	ver := strings.TrimSpace(probe.PkgVersion)
	if ver == "" {
		ver = strings.TrimSpace(meta.Version)
	}
	if ver == "" {
		ver = inferWrapperVersionFromPaths(exeReal, probe.Cmdline)
	}
	if ver == "" {
		ver = inferWrapperVersionFromPath(metaReal)
	}
	return classifyWrapperChildBody(agent, exeReal, probe.Cmdline, ver)
}

// inferWrapperVersionFromPaths extracts a semver segment from exeReal or a Node
// entrypoint script path (scanning all path segments, not just basename).
func inferWrapperVersionFromPaths(exeReal string, cmdline []string) string {
	if v := inferWrapperVersionFromPath(exeReal); v != "" {
		return v
	}
	if isNodeExe(exeReal) {
		if entry := nodeEntryScript(cmdline); entry != "" {
			if v := inferWrapperVersionFromPath(entry); v != "" {
				return v
			}
		}
	}
	return ""
}

// inferWrapperVersionFromPath scans path segments from right to left for an
// explicit semver segment (e.g. ".../claude/versions/2.1.76",
// ".../codex/0.98.0/bin/codex", ".../devin/v1.4.0/devin").
func inferWrapperVersionFromPath(p string) string {
	clean := cleanSlashPath(p)
	if clean == "" {
		return ""
	}
	segs := strings.Split(clean, "/")
	for i := len(segs) - 1; i >= 0; i-- {
		seg := segs[i]
		if seg == "" {
			continue
		}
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
