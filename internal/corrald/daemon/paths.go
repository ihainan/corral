// Package daemon implements the host-side corrald binary: path layout,
// single-instance locking, Unix domain socket RPC server, event bus,
// idempotent write table, hot-update handoff, and CLI subcommands.
package daemon

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
)

// MaxSocketPath is the maximum Unix domain socket path length allowed before
// falling back to a private per-user directory under /tmp.
const MaxSocketPath = 99

// InstanceTokenFileName is the fixed filename under StateDir where corrald
// atomically writes a fresh per-serve random token (mode 0600).
const (
	InstanceTokenFileName     = "instance-token"
	InstanceTokenBytes        = 32  // 256 bits of cryptographic entropy
	MaxInstanceTokenFileBytes = 256 // small upper bound when reading over SFTP
)

var (
	hex12RE       = regexp.MustCompile(`^[0-9a-f]{12}$`)
	versionPartRE = regexp.MustCompile(`^[0-9A-Za-z._+-]{1,128}$`)
	digitsRE      = regexp.MustCompile(`^[0-9]+$`)
)

// MachineIDSource names where the host's machine identifier was obtained.
const (
	MachineIDSourceEtc      = "/etc/machine-id"
	MachineIDSourceDbus     = "/var/lib/dbus/machine-id"
	MachineIDSourceHostname = "hostname"
	MachineIDSourceOverride = "override"
)

// Layout holds all host-side paths for a given (home, uid, machineID) tuple.
type Layout struct {
	Home              string
	UID               uint32
	MachineID         string
	MachineIDSource   string
	VerifiedMachineID string

	LibDir         string // ~/.local/lib/corral
	CurrentSymlink string // ~/.local/lib/corral/corrald
	ReadmePath     string // ~/.local/lib/corral/README.txt
	SharedLockPath string // ~/.local/lib/corral/.corrald-shared.lock

	StateRoot         string // ~/.local/state/corral/corrald
	RunDir            string // ~/.local/state/corral/run (shared flock dir with convoGated)
	StateDir          string // ~/.local/state/corral/corrald/<mid>
	InstallJSON       string // .../<mid>/install.json
	LockPath          string // .../<mid>/corrald.lock
	OpLockPath        string // .../<mid>/op.lock
	MetaJSON          string // .../<mid>/meta.json
	InstanceTokenPath string // .../<mid>/instance-token
	ClientsJSON       string // .../<mid>/clients.json
	LogPath           string // .../<mid>/corrald.log
	OpsDir            string // .../<mid>/ops
	TombstonePath     string // .../<mid>/removing
	FailedJSON        string // .../<mid>/failed.json

	SocketPath       string // .../<mid>/corrald.sock or /tmp/corrald-<uid>-<hash>/corrald.sock
	SocketDir        string // parent directory of SocketPath
	SocketUsesTmpDir bool   // true when SocketPath fell back to /tmp
	RuntimeTokenPath string // non-shared local runtime instance-token path (/run/user/<uid>/... or /tmp/corrald-.../instance-token)
	RuntimeTokenDir  string // private dir created for RuntimeTokenPath under tmpBase, if any
}

// PathOptions configures Layout resolution (primarily for unit tests).
type PathOptions struct {
	Home              string
	UID               *uint32
	MachineID         string
	MachineIDSource   string
	VerifiedMachineID string
	TmpBase           string // defaults to "/tmp"
	MachineIDPaths    []string
	HostnameFn        func() (string, error)
}

// NormalizeInstanceToken validates and normalizes a corrald runtime instance
// token. It trims whitespace, lowercases hex digits, and requires 32..128 hex
// characters (128..512 bits). Returns ("", false) when empty or invalid.
func NormalizeInstanceToken(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) < 32 || len(s) > 128 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return s, true
}

// GenerateInstanceToken generates a fresh cryptographically random 256-bit
// runtime instance token encoded as 64 lowercase hex characters.
func GenerateInstanceToken() (string, error) {
	b := make([]byte, InstanceTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate instance token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// InstanceTokensEqual reports whether a and b are both valid, non-empty
// runtime instance tokens and equal in constant time.
func InstanceTokensEqual(a, b string) bool {
	na, okA := NormalizeInstanceToken(a)
	nb, okB := NormalizeInstanceToken(b)
	if !okA || !okB {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(na), []byte(nb)) == 1
}

// NormalizeVerifiedMachineID validates and normalizes a machine identifier
// obtained from /etc/machine-id or /var/lib/dbus/machine-id. It trims
// whitespace, removes hyphens, lowercases hex digits, and requires 12..64 hex
// characters. Returns ("", false) when the input is empty or invalid.
func NormalizeVerifiedMachineID(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "")
	if len(s) < 12 || len(s) > 64 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return s, true
}

// ResolveMachineID determines the 12-hex-character machine identifier <mid> and
// its source according to spec section 3: /etc/machine-id, then
// /var/lib/dbus/machine-id, then sha256(hostname)[:12].
func ResolveMachineID(paths []string, hostnameFn func() (string, error)) (string, string, error) {
	id, _, src, err := resolveMachineIDFull(paths, hostnameFn)
	return id, src, err
}

// resolveMachineIDFull returns the 12-hex layout MachineID, the full verified
// machine ID (empty when falling back to hostname), and the source.
func resolveMachineIDFull(paths []string, hostnameFn func() (string, error)) (string, string, string, error) {
	if len(paths) == 0 {
		paths = []string{MachineIDSourceEtc, MachineIDSourceDbus}
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if full, ok := NormalizeVerifiedMachineID(string(b)); ok {
			return full[:12], full, p, nil
		}
	}
	if hostnameFn == nil {
		hostnameFn = os.Hostname
	}
	host, err := hostnameFn()
	if err != nil || strings.TrimSpace(host) == "" {
		if err == nil {
			err = errors.New("empty hostname")
		}
		return "", "", "", fmt.Errorf("resolve machine id from hostname: %w", err)
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(host)))
	return hex.EncodeToString(sum[:6]), "", MachineIDSourceHostname, nil
}

// ResolveLayout computes all corrald paths for the current or configured user.
func ResolveLayout(opts PathOptions) (*Layout, error) {
	home := opts.Home
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home directory: %w", err)
		}
	}
	if !filepath.IsAbs(home) || strings.ContainsAny(home, "\x00\n") {
		return nil, fmt.Errorf("invalid home directory %q", home)
	}
	home = filepath.Clean(home)

	uid := uint32(os.Geteuid())
	if opts.UID != nil {
		uid = *opts.UID
	}

	mid := opts.MachineID
	midSrc := opts.MachineIDSource
	verifiedMID := ""
	if mid == "" {
		var err error
		mid, verifiedMID, midSrc, err = resolveMachineIDFull(opts.MachineIDPaths, opts.HostnameFn)
		if err != nil {
			return nil, err
		}
	} else {
		mid = strings.ToLower(strings.TrimSpace(mid))
		if !hex12RE.MatchString(mid) {
			return nil, fmt.Errorf("invalid machine id %q: must be 12 lowercase hex characters", mid)
		}
		if midSrc == "" {
			midSrc = MachineIDSourceOverride
		}
		if midSrc == MachineIDSourceEtc || midSrc == MachineIDSourceDbus {
			verifiedMID = mid
		}
	}
	if opts.VerifiedMachineID != "" {
		v, ok := NormalizeVerifiedMachineID(opts.VerifiedMachineID)
		if !ok {
			return nil, fmt.Errorf("invalid verified machine id %q", opts.VerifiedMachineID)
		}
		verifiedMID = v
	}

	tmpBase := opts.TmpBase
	if tmpBase == "" {
		tmpBase = "/tmp"
	}

	libDir := filepath.Join(home, ".local", "lib", "corral")
	stateBase := filepath.Join(home, ".local", "state", "corral")
	stateRoot := filepath.Join(stateBase, "corrald")
	runDir := filepath.Join(stateBase, "run")
	stateDir := filepath.Join(stateRoot, mid)

	sockPath := filepath.Join(stateDir, "corrald.sock")
	sockDir := stateDir
	usesTmp := false
	tmpHashSum := sha256.Sum256([]byte(mid + home))
	tmpPrivateDir := filepath.Join(tmpBase, fmt.Sprintf("corrald-%d-%s", uid, hex.EncodeToString(tmpHashSum[:4])))
	if len(sockPath) > MaxSocketPath {
		sockDir = tmpPrivateDir
		sockPath = filepath.Join(sockDir, "corrald.sock")
		usesTmp = true
	}

	// Non-shared local runtime path for instance-token so cloned hosts sharing
	// an NFS home directory never read each other's token.
	var runtimeTokenPath, runtimeTokenDir string
	if opts.TmpBase == "" {
		runUserDir := fmt.Sprintf("/run/user/%d", uid)
		if info, err := os.Lstat(runUserDir); err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid == uid {
				runtimeTokenPath = filepath.Join(runUserDir, fmt.Sprintf("corrald-%s.%s", mid, InstanceTokenFileName))
			}
		}
	}
	if runtimeTokenPath == "" {
		runtimeTokenDir = tmpPrivateDir
		runtimeTokenPath = filepath.Join(tmpPrivateDir, InstanceTokenFileName)
	}

	return &Layout{
		Home:              home,
		UID:               uid,
		MachineID:         mid,
		MachineIDSource:   midSrc,
		VerifiedMachineID: verifiedMID,
		LibDir:            libDir,
		CurrentSymlink:    filepath.Join(libDir, "corrald"),
		ReadmePath:        filepath.Join(libDir, "README.txt"),
		SharedLockPath:    filepath.Join(libDir, ".corrald-shared.lock"),
		StateRoot:         stateRoot,
		RunDir:            runDir,
		StateDir:          stateDir,
		InstallJSON:       filepath.Join(stateDir, "install.json"),
		LockPath:          filepath.Join(stateDir, "corrald.lock"),
		OpLockPath:        filepath.Join(stateDir, "op.lock"),
		MetaJSON:          filepath.Join(stateDir, "meta.json"),
		InstanceTokenPath: filepath.Join(stateDir, InstanceTokenFileName),
		ClientsJSON:       filepath.Join(stateDir, "clients.json"),
		LogPath:           filepath.Join(stateDir, "corrald.log"),
		OpsDir:            filepath.Join(stateDir, "ops"),
		TombstonePath:     filepath.Join(stateDir, "removing"),
		FailedJSON:        filepath.Join(stateDir, "failed.json"),
		SocketPath:        sockPath,
		SocketDir:         sockDir,
		SocketUsesTmpDir:  usesTmp,
		RuntimeTokenPath:  runtimeTokenPath,
		RuntimeTokenDir:   runtimeTokenDir,
	}, nil
}

// VersionDir returns ~/.local/lib/corral/corrald-<version>-<release>.
func (l *Layout) VersionDir(version string, release int64) (string, error) {
	if err := validateVersionToken(version); err != nil {
		return "", err
	}
	if release < 0 {
		return "", fmt.Errorf("negative release %d", release)
	}
	return filepath.Join(l.LibDir, fmt.Sprintf("corrald-%s-%d", version, release)), nil
}

// VersionBinary returns ~/.local/lib/corral/corrald-<version>-<release>/corrald.
func (l *Layout) VersionBinary(version string, release int64) (string, error) {
	dir, err := l.VersionDir(version, release)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "corrald"), nil
}

// OpPath returns ~/.local/state/corral/corrald/<mid>/ops/<op>.json.
func (l *Layout) OpPath(opID string) (string, error) {
	if opID == "" || strings.ContainsAny(opID, "/\\\x00..") {
		return "", fmt.Errorf("invalid op id %q", opID)
	}
	return filepath.Join(l.OpsDir, opID+".json"), nil
}

// StageDir returns ~/.local/state/corral/corrald/<mid>/stage-<op>.
func (l *Layout) StageDir(opID string) (string, error) {
	if opID == "" || strings.ContainsAny(opID, "/\\\x00..") {
		return "", fmt.Errorf("invalid op id %q", opID)
	}
	return filepath.Join(l.StateDir, "stage-"+opID), nil
}

func validateVersionToken(version string) error {
	if !versionPartRE.MatchString(version) || strings.Contains(version, "..") {
		return fmt.Errorf("invalid version %q", version)
	}
	return nil
}

// ParseVersionDirName strictly validates a corrald version directory basename
// of the form "corrald-<Version>-<Release>" where Release is a non-negative
// decimal integer and Version is a valid version token. Unrelated directories
// such as "corrald-backups" return ok=false.
func ParseVersionDirName(name string) (version string, release int64, ok bool) {
	if !strings.HasPrefix(name, "corrald-") {
		return "", 0, false
	}
	rest := strings.TrimPrefix(name, "corrald-")
	idx := strings.LastIndexByte(rest, '-')
	if idx <= 0 || idx+1 >= len(rest) {
		return "", 0, false
	}
	ver := rest[:idx]
	relStr := rest[idx+1:]
	if err := validateVersionToken(ver); err != nil {
		return "", 0, false
	}
	if !digitsRE.MatchString(relStr) {
		return "", 0, false
	}
	var rel int64
	for i := 0; i < len(relStr); i++ {
		d := int64(relStr[i] - '0')
		if rel > (1<<62)/10 {
			return "", 0, false
		}
		rel = rel*10 + d
	}
	return ver, rel, true
}

// EnsureLibDir creates ~/.local/lib/corral if absent and verifies it is a real
// directory (not a symlink) owned by l.UID and not group/other writable.
func (l *Layout) EnsureLibDir() error {
	if err := os.MkdirAll(l.LibDir, 0o755); err != nil {
		return err
	}
	return CheckNonWritableDir(l.LibDir, l.UID)
}

// CheckNonWritableDir verifies dir is a real directory (not a symlink), owned
// by expectedUID, and not group- or world-writable (perm & 0022 == 0).
func CheckNonWritableDir(dir string, expectedUID uint32) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("lstat %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("directory %s is a symlink", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("path %s is not a directory", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("stat metadata unavailable for %s", dir)
	}
	if st.Uid != expectedUID {
		return fmt.Errorf("directory %s is owned by uid %d, expected %d", dir, st.Uid, expectedUID)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("directory %s is group/other writable (%04o)", dir, info.Mode().Perm())
	}
	return nil
}

// EnsureStateDir creates the host state directory (0700) and ops directory
// (0700), verifying that StateDir is a real directory owned by l.UID.
func (l *Layout) EnsureStateDir() error {
	if err := os.MkdirAll(l.StateDir, 0o700); err != nil {
		return err
	}
	if err := EnsureSecureDir(l.StateDir, l.UID); err != nil {
		return err
	}
	if err := os.MkdirAll(l.OpsDir, 0o700); err != nil {
		return err
	}
	return EnsureSecureDir(l.OpsDir, l.UID)
}

// EnsureRunDir creates ~/.local/state/corral/run with mode 0700 if absent,
// and verifies it is a real directory (not a symlink) owned by l.UID.
// If the path already exists and fails validation (e.g. symlink, non-directory,
// or wrong owner), it is left untouched and an error is returned so callers
// skip it without failing daemon startup.
func (l *Layout) EnsureRunDir() error {
	if l.RunDir == "" {
		return errors.New("empty run dir")
	}
	info, err := os.Lstat(l.RunDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("lstat %s: %w", l.RunDir, err)
		}
		parent := filepath.Dir(l.RunDir)
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return err
		}
		if pinfo, perr := os.Lstat(parent); perr != nil {
			return fmt.Errorf("lstat %s: %w", parent, perr)
		} else if pinfo.Mode()&os.ModeSymlink != 0 || !pinfo.IsDir() {
			return fmt.Errorf("parent %s is not a real directory", parent)
		}
		if err := os.Mkdir(l.RunDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("mkdir %s: %w", l.RunDir, err)
		}
		info, err = os.Lstat(l.RunDir)
		if err != nil {
			return fmt.Errorf("lstat %s: %w", l.RunDir, err)
		}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("directory %s is a symlink", l.RunDir)
	}
	if !info.IsDir() {
		return fmt.Errorf("path %s is not a directory", l.RunDir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("stat metadata unavailable for %s", l.RunDir)
	}
	if st.Uid != l.UID {
		return fmt.Errorf("directory %s is owned by uid %d, expected %d", l.RunDir, st.Uid, l.UID)
	}
	return nil
}

// EnsureSocketDir creates and validates the socket parent directory. When
// falling back to /tmp, it strictly checks that the directory is not a symlink,
// is owned by expectedUID, and has mode 0700.
func (l *Layout) EnsureSocketDir() error {
	if !l.SocketUsesTmpDir {
		return l.EnsureStateDir()
	}
	if err := os.Mkdir(l.SocketDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create socket dir %s: %w", l.SocketDir, err)
	}
	return EnsureSecureDir(l.SocketDir, l.UID)
}

// EnsureSecureDir verifies dir is a real directory (not a symlink), owned by
// expectedUID, and restricted to mode 0700. If it is owned by another user or
// is a symlink or non-directory, it returns an error without modifying it.
func EnsureSecureDir(dir string, expectedUID uint32) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("lstat %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("directory %s is a symlink", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("path %s is not a directory", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("stat metadata unavailable for %s", dir)
	}
	if st.Uid != expectedUID {
		return fmt.Errorf("directory %s is owned by uid %d, expected %d", dir, st.Uid, expectedUID)
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("chmod 0700 %s: %w", dir, err)
		}
		info2, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("re-lstat %s: %w", dir, err)
		}
		st2, ok := info2.Sys().(*syscall.Stat_t)
		if !ok || info2.Mode()&os.ModeSymlink != 0 || !info2.IsDir() || st2.Uid != expectedUID || info2.Mode().Perm() != 0o700 {
			return fmt.Errorf("directory %s failed post-chmod verification", dir)
		}
	}
	return nil
}

// TombstoneExists reports whether the removing tombstone file exists.
func (l *Layout) TombstoneExists() bool {
	_, err := os.Lstat(l.TombstonePath)
	return err == nil
}

const maxTrustedSymlinkHops = 16

var (
	testTrustedTmuxRootMu sync.RWMutex
	testTrustedTmuxRoot   string
)

// SetTrustedTmuxCheckRootForTest sets the starting directory from which
// OpenTrustedTmuxBinary and ValidateTmuxBinary check ancestor permissions and
// ownership (defaulting to "/" in production). It is strictly restricted to
// `go test` binaries (panicking if called outside `go test`) so production
// code always validates the complete chain from "/".
func SetTrustedTmuxCheckRootForTest(root string) func() {
	if flag.Lookup("test.v") == nil {
		panic("daemon.SetTrustedTmuxCheckRootForTest called outside go test")
	}
	clean := "/"
	if root != "" {
		if !filepath.IsAbs(root) || strings.ContainsAny(root, "\x00\n") {
			panic(fmt.Sprintf("invalid trusted tmux check root %q", root))
		}
		clean = filepath.Clean(root)
	}
	testTrustedTmuxRootMu.Lock()
	prev := testTrustedTmuxRoot
	testTrustedTmuxRoot = clean
	testTrustedTmuxRootMu.Unlock()
	return func() {
		testTrustedTmuxRootMu.Lock()
		testTrustedTmuxRoot = prev
		testTrustedTmuxRootMu.Unlock()
	}
}

func effectiveTrustedTmuxRoot() string {
	// Production binaries do not link the testing package so test.v is never
	// registered; always check from "/".
	if flag.Lookup("test.v") == nil {
		return "/"
	}
	testTrustedTmuxRootMu.RLock()
	r := testTrustedTmuxRoot
	testTrustedTmuxRootMu.RUnlock()
	if r == "" {
		return "/"
	}
	return r
}

// OpenTrustedTmuxBinary verifies that candidatePath is an absolute path named
// "tmux" and opens the final regular executable file descriptor with O_NOFOLLOW
// after validating every ancestor directory from "/" down to the file (both
// along the candidate path up to any symlink and along the entire resolved real
// path). Every directory, symlink, and final executable must be owned by root
// (uid 0) or expectedUID — unmapped overflowuid owners are strictly rejected —
// and every directory and the final file must not be group- or world-writable
// (mode & 0022 == 0). The caller must close the returned *os.File.
func OpenTrustedTmuxBinary(candidatePath string, expectedUID uint32) (*os.File, string, error) {
	return openTrustedTmuxBinaryFrom(effectiveTrustedTmuxRoot(), candidatePath, expectedUID)
}

func openTrustedTmuxBinaryFrom(checkRoot, candidatePath string, expectedUID uint32) (*os.File, string, error) {
	if candidatePath == "" || !filepath.IsAbs(candidatePath) || strings.ContainsAny(candidatePath, "\x00\n") {
		return nil, "", fmt.Errorf("tmux path must be a clean absolute path: %q", candidatePath)
	}
	if checkRoot == "" {
		checkRoot = "/"
	} else {
		checkRoot = filepath.Clean(checkRoot)
	}
	cur := filepath.Clean(candidatePath)
	if filepath.Base(cur) != "tmux" {
		return nil, "", fmt.Errorf("tmux path basename must be \"tmux\": %q", candidatePath)
	}

	hops := 0
	for {
		walkRoot := "/"
		relPath := strings.TrimPrefix(cur, "/")
		if checkRoot != "/" && strings.HasPrefix(cur, checkRoot+"/") {
			walkRoot = checkRoot
			relPath = strings.TrimPrefix(cur, checkRoot+"/")
		}

		openRootFlags := syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_CLOEXEC
		if walkRoot != "/" {
			openRootFlags |= syscall.O_NOFOLLOW
		}
		dirFD, err := syscall.Open(walkRoot, openRootFlags, 0)
		if err != nil {
			return nil, "", fmt.Errorf("open %s: %w", walkRoot, err)
		}
		if err := checkTrustedFD(dirFD, walkRoot, true, expectedUID); err != nil {
			_ = syscall.Close(dirFD)
			return nil, "", err
		}

		parts := strings.Split(relPath, "/")
		curPrefix := walkRoot
		if walkRoot == "/" {
			curPrefix = ""
		}
		restarted := false

		for i, seg := range parts {
			if seg == "" || seg == "." || seg == ".." {
				_ = syscall.Close(dirFD)
				return nil, "", fmt.Errorf("invalid path segment in %q", cur)
			}
			isLeaf := i == len(parts)-1
			segPath := curPrefix + "/" + seg

			if !isLeaf {
				nextFD, err := syscall.Openat(dirFD, seg, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
				_ = syscall.Close(dirFD)
				if err == nil {
					if err := checkTrustedFD(nextFD, segPath, true, expectedUID); err != nil {
						_ = syscall.Close(nextFD)
						return nil, "", err
					}
					dirFD = nextFD
					curPrefix = segPath
					continue
				}
				if !errors.Is(err, syscall.ELOOP) && !errors.Is(err, syscall.ENOTDIR) {
					return nil, "", fmt.Errorf("open tmux ancestor %s: %w", segPath, err)
				}
				// On Linux, openat(O_DIRECTORY|O_NOFOLLOW) returns ENOTDIR (not
				// ELOOP) when seg is a symlink to a directory, as well as when
				// seg is a non-directory regular file. Verify via lstat that it
				// is actually a trusted symlink before following it.
				if symErr := checkTrustedSymlink(segPath, expectedUID); symErr != nil {
					if errors.Is(symErr, errNotSymlink) {
						return nil, "", fmt.Errorf("open tmux ancestor %s: %w", segPath, err)
					}
					return nil, "", symErr
				}
				hops++
				if hops > maxTrustedSymlinkHops {
					return nil, "", fmt.Errorf("tmux path %q exceeds symlink hop limit", candidatePath)
				}
				target, err := os.Readlink(segPath)
				if err != nil {
					return nil, "", fmt.Errorf("readlink %s: %w", segPath, err)
				}
				resolvedSeg := target
				if !filepath.IsAbs(target) {
					resolvedSeg = filepath.Join(filepath.Dir(segPath), target)
				}
				nextParts := append([]string{resolvedSeg}, parts[i+1:]...)
				cur = filepath.Clean(filepath.Join(nextParts...))
				if filepath.Base(cur) != "tmux" {
					return nil, "", fmt.Errorf("resolved tmux target must be named \"tmux\": %q", cur)
				}
				restarted = true
				break
			}

			fileFD, err := syscall.Openat(dirFD, seg, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
			_ = syscall.Close(dirFD)
			if err == nil {
				if err := checkTrustedFD(fileFD, segPath, false, expectedUID); err != nil {
					_ = syscall.Close(fileFD)
					return nil, "", err
				}
				return os.NewFile(uintptr(fileFD), segPath), segPath, nil
			}
			if !errors.Is(err, syscall.ELOOP) {
				return nil, "", fmt.Errorf("open tmux binary %s: %w", segPath, err)
			}
			if err := checkTrustedSymlink(segPath, expectedUID); err != nil {
				return nil, "", err
			}
			hops++
			if hops > maxTrustedSymlinkHops {
				return nil, "", fmt.Errorf("tmux path %q exceeds symlink hop limit", candidatePath)
			}
			target, err := os.Readlink(segPath)
			if err != nil {
				return nil, "", fmt.Errorf("readlink %s: %w", segPath, err)
			}
			next := target
			if !filepath.IsAbs(target) {
				next = filepath.Join(filepath.Dir(segPath), target)
			}
			cur = filepath.Clean(next)
			if filepath.Base(cur) != "tmux" {
				return nil, "", fmt.Errorf("resolved tmux target must be named \"tmux\": %q", cur)
			}
			restarted = true
			break
		}

		if !restarted {
			return nil, "", fmt.Errorf("failed to resolve tmux path %q", candidatePath)
		}
	}
}

// ValidateTmuxBinary verifies candidatePath with OpenTrustedTmuxBinary and
// returns its resolved real path.
func ValidateTmuxBinary(candidatePath string, expectedUID uint32) (string, error) {
	f, resolved, err := OpenTrustedTmuxBinary(candidatePath, expectedUID)
	if err != nil {
		return "", err
	}
	_ = f.Close()
	return resolved, nil
}

func checkTrustedFD(fd int, path string, wantDir bool, expectedUID uint32) error {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return fmt.Errorf("fstat %s: %w", path, err)
	}
	if st.Uid != 0 && st.Uid != expectedUID {
		return fmt.Errorf("%s owned by uid %d (want 0 or %d)", path, st.Uid, expectedUID)
	}
	if st.Mode&0o022 != 0 {
		return fmt.Errorf("%s is writable by group or others (mode %04o)", path, st.Mode&0o7777)
	}
	if wantDir {
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			return fmt.Errorf("%s is not a directory", path)
		}
		return nil
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return fmt.Errorf("tmux path %s is not a regular file", path)
	}
	if st.Mode&0o111 == 0 {
		return fmt.Errorf("tmux binary %s is not executable", path)
	}
	return nil
}

var errNotSymlink = errors.New("not a symlink")

func checkTrustedSymlink(path string, expectedUID uint32) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("lstat symlink %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("%s: %w", path, errNotSymlink)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("stat metadata unavailable for symlink %s", path)
	}
	if st.Uid != 0 && st.Uid != expectedUID {
		return fmt.Errorf("symlink %s owned by uid %d (want 0 or %d)", path, st.Uid, expectedUID)
	}
	return nil
}
