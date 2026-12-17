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

func hasPathSuffix(p string, suffixes ...string) bool {
	clean := filepath.ToSlash(filepath.Clean(p))
	for _, s := range suffixes {
		if strings.HasSuffix(clean, s) {
			return true
		}
	}
	return false
}

func hasPathSegment(p string, sub string) bool {
	return strings.Contains(filepath.ToSlash(filepath.Clean(p)), sub)
}

// wrapperNativeWhitelist registers the verified native body forms for all five
// supported agents (pivot-v7 §1 & §3, pivot-v8 §1, pivot-v9 §1).
//
// New major versions outside [MinVersion, MaxVersion] default to "unknown"
// until verified and added here. Forwarding launchers (specifically Codex's
// npm launcher `node .../@openai/codex/bin/codex.js`) are deliberately NOT
// whitelisted and are explicitly classified as wrapperBodyLauncher.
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
			return hasPathSegment(exeReal, "/.local/share/claude/versions/") ||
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
			for _, arg := range cmdline[1:] {
				clean := filepath.ToSlash(filepath.Clean(arg))
				if strings.HasSuffix(clean, "/@anthropic-ai/claude-code/cli.js") ||
					strings.HasSuffix(clean, "/@anthropic-ai/claude-code/bin/claude.js") {
					return true
				}
			}
			return false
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
			return hasPathSegment(exeReal, "/@openai/codex") ||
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
			return hasPathSegment(exeReal, "/opencode") ||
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
			return hasPathSegment(exeReal, "/.local/share/devin/") ||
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
			return hasPathSegment(exeReal, "/antigravity") ||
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
	clean := filepath.ToSlash(filepath.Clean(dir))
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
	clean := filepath.ToSlash(filepath.Clean(exeReal))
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
	for _, arg := range cmdline[1:] {
		clean := filepath.ToSlash(filepath.Clean(arg))
		if strings.HasSuffix(clean, "/@openai/codex/bin/codex.js") ||
			strings.HasSuffix(clean, "/codex/bin/codex.js") ||
			strings.HasSuffix(clean, "/bin/codex.js") {
			return true
		}
	}
	return false
}

// classifyWrapperChildBody determines whether a live child process observed via
// /proc/<child>/exe and /proc/<child>/cmdline is a verified native body, a
// known forwarding launcher, or an unknown/unverified form.
//
// Rules (pivot-v7 §1 & §3, pivot-v8 §1, pivot-v9 §1):
//   - Only /proc/<child>/exe + cmdline are consulted (never scanner heuristics).
//   - Shell/script interpreters (sh, dash, bash, zsh, python, etc.) are ALWAYS unknown.
//   - npm Codex launcher is ALWAYS wrapperBodyLauncher (exit code unknown, never alerts).
//   - If version is known and falls outside [MinVersion, MaxVersion], ALWAYS unknown.
func classifyWrapperChildBody(agent, exeReal string, cmdline []string, version string) wrapperBodyClass {
	exeReal = strings.TrimSpace(strings.TrimSuffix(exeReal, " (deleted)"))
	if exeReal == "" || !strings.HasPrefix(exeReal, "/") {
		return wrapperBodyUnknown
	}
	if isDisallowedShellExe(exeReal) {
		return wrapperBodyUnknown
	}
	if agent == "codex" && isCodexNPMLauncher(exeReal, cmdline) {
		return wrapperBodyLauncher
	}
	if isWrapperTestAllowedNative(agent, exeReal) {
		if version != "" && !wrapperVersionInRange(version, "0.1.0", "2.99.99") {
			return wrapperBodyUnknown
		}
		return wrapperBodyNative
	}
	if version == "" {
		version = inferWrapperVersionFromPath(exeReal)
	}
	for _, entry := range wrapperNativeWhitelist {
		if entry.Agent != agent {
			continue
		}
		if !entry.Match(exeReal, cmdline) {
			continue
		}
		if version != "" && !wrapperVersionInRange(version, entry.MinVersion, entry.MaxVersion) {
			return wrapperBodyUnknown
		}
		return wrapperBodyNative
	}
	return wrapperBodyUnknown
}

// inferWrapperVersionFromPath extracts an explicit semver segment from an
// executable path when present (e.g. ".../claude/versions/9.0.0").
func inferWrapperVersionFromPath(exeReal string) string {
	base := filepath.Base(exeReal)
	if _, _, _, ok := parseSemverTriple(base); ok {
		return base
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
