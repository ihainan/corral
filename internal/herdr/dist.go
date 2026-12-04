package herdr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	// MinVersion is the minimum herdr version supported by Corral.
	MinVersion = "0.9.5"
	// BundledVersion is the pinned herdr release version bundled with Corral.
	BundledVersion = "0.9.5"
)

// ErrDistUnavailable is returned when no bundled herdr binaries are available
// on the gateway.
var ErrDistUnavailable = errors.New("herdr binaries are not available on this gateway")

// SupportedPlatforms lists the "<os>-<arch>" subdirectories scanned under
// CORRAL_HERDR_DIR.
var SupportedPlatforms = []string{
	"linux-amd64",
	"linux-arm64",
	"darwin-amd64",
	"darwin-arm64",
}

// PlatformBinary describes one platform's bundled herdr executable on the gateway.
type PlatformBinary struct {
	OS     string
	Arch   string
	Path   string
	SHA256 string
	Size   int64
}

// Dist holds the loaded herdr distribution binaries and version metadata served
// by the gateway.
type Dist struct {
	Dir      string
	Version  string
	Binaries map[string]*PlatformBinary // key: "<os>-<arch>", e.g. "linux-amd64"
}

type distVersionFile struct {
	Version string `json:"version"`
}

// LoadDist inspects dir for any supported "<os>-<arch>/herdr" binaries, computes
// their SHA-256 digests, and reads version.json when present.
func LoadDist(dir string) (*Dist, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, ErrDistUnavailable
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrDistUnavailable, dir)
	}

	bins := make(map[string]*PlatformBinary, len(SupportedPlatforms))
	for _, plat := range SupportedPlatforms {
		osName, arch, _ := strings.Cut(plat, "-")
		p := filepath.Join(dir, plat, "herdr")
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		sum, err := hashFileSHA256(p)
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", p, err)
		}
		bins[plat] = &PlatformBinary{
			OS:     osName,
			Arch:   arch,
			Path:   p,
			SHA256: sum,
			Size:   info.Size(),
		}
	}
	if len(bins) == 0 {
		return nil, fmt.Errorf("%w: no platform binaries in %s", ErrDistUnavailable, dir)
	}

	ver := BundledVersion
	verPath := filepath.Join(dir, "version.json")
	if raw, err := os.ReadFile(verPath); err == nil {
		var vf distVersionFile
		if err := json.Unmarshal(raw, &vf); err != nil {
			return nil, fmt.Errorf("parse %s: %w", verPath, err)
		}
		if parsed := ParseVersion(vf.Version); parsed != "" {
			ver = parsed
		}
	}

	return &Dist{
		Dir:      dir,
		Version:  ver,
		Binaries: bins,
	}, nil
}

// Binary returns the bundled binary for canonical osName ("linux", "darwin")
// and arch ("amd64", "arm64").
func (d *Dist) Binary(osName, arch string) (*PlatformBinary, bool) {
	if d == nil || osName == "" || arch == "" {
		return nil, false
	}
	b, ok := d.Binaries[osName+"-"+arch]
	return b, ok
}

// Select normalizes rawOS (`uname -s`) and rawMachine (`uname -m`) and returns
// the matching bundled binary or a structured InstallError.
func (d *Dist) Select(rawOS, rawMachine string) (*PlatformBinary, *InstallError) {
	osName := NormalizeOS(rawOS)
	arch := NormalizeArch(rawMachine)
	if osName == "" || arch == "" {
		return nil, &InstallError{
			Code:    ErrCodeUnknownPlatform,
			OS:      FriendlyOS(rawOS),
			Arch:    arch,
			Machine: AllowlistedMachine(rawMachine),
			Detail:  "could not determine host operating system or architecture",
		}
	}
	bin, ok := d.Binary(osName, arch)
	if !ok {
		return nil, &InstallError{
			Code:    ErrCodeUnsupportedPlatform,
			OS:      FriendlyOS(rawOS),
			Arch:    arch,
			Machine: AllowlistedMachine(rawMachine),
			Detail:  "no bundled herdr binary for this platform",
		}
	}
	return bin, nil
}

// SanitizePrintableASCII keeps only printable ASCII characters (0x20..0x7E),
// trims whitespace, and truncates to at most maxLen bytes.
func SanitizePrintableASCII(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" || maxLen <= 0 {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			continue
		}
		b.WriteByte(byte(r))
		if b.Len() >= maxLen {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// AuditOS maps a raw or friendly OS string strictly to an allowlisted lowercase
// value for audit logs ("linux", "darwin", "freebsd", "openbsd", "netbsd",
// "windows"), "" if empty, or "other" for anything unrecognized.
func AuditOS(raw string) string {
	s := strings.ToLower(SanitizePrintableASCII(raw, 32))
	switch s {
	case "":
		return ""
	case "linux":
		return "linux"
	case "darwin", "macos":
		return "darwin"
	case "freebsd", "openbsd", "netbsd", "windows":
		return s
	default:
		return "other"
	}
}

// AuditArch maps a raw machine/arch string strictly to an allowlisted canonical
// architecture for audit logs ("amd64", "arm64", "386", "arm", "riscv64",
// "ppc64le", "s390x"), "" if empty, or "other" for anything unrecognized.
func AuditArch(raw string) string {
	a := NormalizeArch(raw)
	switch a {
	case "":
		return ""
	case "amd64", "arm64", "386", "arm", "riscv64", "ppc64le", "s390x":
		return a
	default:
		return "other"
	}
}

// NormalizeOS maps `uname -s` output strictly to an allowlisted lowercase OS
// token, "" if empty, or "other" for anything unrecognized.
func NormalizeOS(raw string) string {
	return AuditOS(raw)
}

// FriendlyOS maps raw `uname -s` strictly to an allowlisted user-facing OS name
// ("Linux", "macOS", "FreeBSD", "OpenBSD", "NetBSD", "Windows"), "" if empty,
// or "other" for anything unrecognized.
func FriendlyOS(raw string) string {
	s := strings.ToLower(SanitizePrintableASCII(raw, 32))
	switch s {
	case "":
		return ""
	case "darwin", "macos":
		return "macOS"
	case "linux":
		return "Linux"
	case "freebsd":
		return "FreeBSD"
	case "openbsd":
		return "OpenBSD"
	case "netbsd":
		return "NetBSD"
	case "windows":
		return "Windows"
	default:
		return "other"
	}
}

// NormalizeArch maps `uname -m` output strictly to an allowlisted canonical
// architecture name ("amd64", "arm64", "386", "arm", "riscv64", "ppc64le",
// "s390x"), "" if empty, or "other" for anything unrecognized.
func NormalizeArch(machine string) string {
	m := strings.ToLower(SanitizePrintableASCII(machine, 32))
	switch m {
	case "":
		return ""
	case "x86_64", "amd64", "x64":
		return "amd64"
	case "aarch64", "arm64", "arm64e":
		return "arm64"
	case "i386", "i486", "i586", "i686", "x86":
		return "386"
	case "armv7l", "armv7", "armv6l", "armhf", "arm":
		return "arm"
	case "riscv64":
		return "riscv64"
	case "ppc64le":
		return "ppc64le"
	case "s390x":
		return "s390x"
	default:
		return "other"
	}
}

// AllowlistedMachine maps raw `uname -m` strictly to an allowlisted machine
// token, "" if empty, or "other" for anything unrecognized.
func AllowlistedMachine(raw string) string {
	m := strings.ToLower(SanitizePrintableASCII(raw, 32))
	switch m {
	case "":
		return ""
	case "x86_64", "amd64", "x64",
		"aarch64", "arm64", "arm64e",
		"i386", "i486", "i586", "i686", "x86",
		"armv7l", "armv7", "armv6l", "armhf", "arm",
		"riscv64", "ppc64le", "s390x":
		return m
	default:
		return "other"
	}
}

var semverRE = regexp.MustCompile(`(?i)\bv?(\d+)\.(\d+)(?:\.(\d+))?(?:-[0-9A-Za-z.-]+)?\b`)

// ParseVersion extracts the first semver token (e.g. "0.9.5") from `herdr --version`
// output. Returns "" if no valid version token is present.
func ParseVersion(raw string) string {
	s := cleanLine(raw, 128)
	if s == "" {
		return ""
	}
	m := semverRE.FindStringSubmatch(s)
	if len(m) < 3 {
		return ""
	}
	if m[3] == "" {
		return m[1] + "." + m[2] + ".0"
	}
	return m[1] + "." + m[2] + "." + m[3]
}

// VersionAtLeast reports whether ver parses as a semver greater than or equal to min.
func VersionAtLeast(ver, min string) bool {
	va, okA := parseSemverTuple(ver)
	vb, okB := parseSemverTuple(min)
	if !okA || !okB {
		return false
	}
	for i := 0; i < 3; i++ {
		if va[i] != vb[i] {
			return va[i] > vb[i]
		}
	}
	return true
}

func parseSemverTuple(raw string) ([3]int, bool) {
	var out [3]int
	m := semverRE.FindStringSubmatch(cleanLine(raw, 128))
	if len(m) < 3 {
		return out, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	pat := 0
	var err3 error
	if m[3] != "" {
		pat, err3 = strconv.Atoi(m[3])
	}
	if err1 != nil || err2 != nil || err3 != nil {
		return out, false
	}
	return [3]int{maj, min, pat}, true
}

func cleanLine(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= maxLen {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func hashFileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
