package gw

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/sshx"
)

// CommandTag marks $0 on every remote corrald helper command so it is easy to
// identify in process lists and logs.
const CommandTag = "corral-corrald"

// MinFreeKB is the minimum free space required in $HOME to install or upgrade
// corrald (~30 MB, matching consent-design.md).
var MinFreeKB int64 = 30 << 10

// MaxSocketPath matches daemon.MaxSocketPath (Unix sun_path headroom).
const MaxSocketPath = 99

var (
	uidRE  = regexp.MustCompile(`^[0-9]{1,10}$`)
	opIDRE = regexp.MustCompile(`^[0-9A-Za-z_-]{8,96}$`)
)

// ArchMap maps `uname -m` values to Go/distribution architecture names.
var ArchMap = map[string]string{
	"x86_64":  "amd64",
	"amd64":   "amd64",
	"aarch64": "arm64",
	"arm64":   "arm64",
}

func shellScript(body string, vars ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(vars); i += 2 {
		b.WriteString(vars[i] + "=" + sshx.QuoteShell(vars[i+1]) + "\n")
	}
	b.WriteString(body)
	return "sh -c " + sshx.QuoteShell(b.String()) + " " + CommandTag
}

// ParseKeyValues parses key=value lines (keeping the first value for each key).
func ParseKeyValues(out []byte) map[string]string {
	m := make(map[string]string)
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if ok {
			if _, seen := m[k]; !seen {
				m[k] = v
			}
		}
	}
	return m
}

// ParseLeftLines extracts `left=<path>\t<reason>` lines from uninstall output.
func ParseLeftLines(out []byte) []LeftItem {
	var items []LeftItem
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "left=") {
			continue
		}
		rest := strings.TrimPrefix(line, "left=")
		p, reason, _ := strings.Cut(rest, "\t")
		p = strings.TrimSpace(p)
		if p != "" {
			items = append(items, LeftItem{Path: p, Reason: strings.TrimSpace(reason)})
		}
	}
	return items
}

// LeftItem is a path that could not be deleted during uninstall.
type LeftItem struct {
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
}

// HostProbe holds the parsed result of ProbeCommand.
type HostProbe struct {
	OS                string // uname -s: Linux, Darwin, ...
	Machine           string // uname -m: x86_64, aarch64, ...
	Arch              string // mapped: amd64, arm64, or ""
	UID               string
	Home              string
	FreeKB            int64 // -1 if unknown
	MachineID         string
	MachineIDSrc      string
	VerifiedMachineID string
	HomeWritable      bool
	HasTombstone      bool
	HasSymlink        bool
	HasInstall        bool
	HasClients        bool
	HasStateFiles     bool
	HasLibFiles       bool
	HasRunDir         bool
	CurrentTarget     string
	Stages            []string
	Versions          []string

	// Computed paths mirroring internal/corrald/daemon/paths.go.
	LibDir            string
	CurrentBin        string
	StateRoot         string
	StateDir          string
	InstallJSON       string
	MetaJSON          string
	InstanceTokenPath string
	ClientsJSON       string
	FailedJSON        string
	OpsDir            string
	TombstonePath     string
	SocketPath        string
}

// HasAnyOwnedFiles reports whether the host probe observed any corrald-owned
// file, directory, lock, metadata, or stage directory on the host (Fix11 Item #6).
func (p *HostProbe) HasAnyOwnedFiles() bool {
	if p == nil {
		return false
	}
	return p.HasSymlink || p.HasInstall || p.HasTombstone || p.HasClients ||
		p.HasStateFiles || p.HasLibFiles || p.HasRunDir ||
		len(p.Versions) > 0 || len(p.Stages) > 0
}

// UIDInt64 returns the parsed numeric UID or -1 if unavailable.
func (p *HostProbe) UIDInt64() int64 {
	if p == nil || !uidRE.MatchString(p.UID) {
		return -1
	}
	n, err := strconv.ParseInt(p.UID, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// ProbeCommand inspects the target host without writing permanent files:
// OS, arch, uid, home, free space, machine id, writability, existing install,
// tombstone, version directories, and leftover stage directories.
func ProbeCommand() string {
	return shellScript(`echo "os=$(uname -s 2>/dev/null)"
echo "machine=$(uname -m 2>/dev/null)"
echo "uid=$(id -u 2>/dev/null)"
echo "home=$HOME"
echo "free_kb=$(df -Pk "$HOME" 2>/dev/null | awk 'NR==2 {print $4}')"
if [ -r /etc/machine-id ]; then
  echo "etc_mid=$(head -n 1 /etc/machine-id 2>/dev/null | tr -d ' \t\r\n-')"
fi
if [ -r /var/lib/dbus/machine-id ]; then
  echo "dbus_mid=$(head -n 1 /var/lib/dbus/machine-id 2>/dev/null | tr -d ' \t\r\n-')"
fi
echo "hostname=$(hostname 2>/dev/null)"
if [ -w "$HOME" ]; then
  echo "home_writable=1"
else
  echo "home_writable=0"
fi
L="$HOME/.local/lib/corral"
if [ -e "$L/corrald" ] || [ -L "$L/corrald" ]; then
  echo "has_symlink=1"
  tgt=$(readlink "$L/corrald" 2>/dev/null || true)
  echo "current_target=$tgt"
fi
if [ -d "$L" ]; then
  if [ -e "$L/README.txt" ] || [ -L "$L/README.txt" ] || [ -e "$L/.corrald-shared.lock" ] || [ -L "$L/.corrald-shared.lock" ]; then
    echo "has_lib_files=1"
  fi
  for f in "$L"/.corrald.tmp.* "$L"/.README.txt.tmp.*; do
    if [ -e "$f" ] || [ -L "$f" ]; then
      echo "lib_tmp=$(basename "$f")"
    fi
  done
  for d in "$L"/corrald-*; do
    [ -d "$d" ] && [ ! -L "$d" ] && echo "version_dir=$(basename "$d")"
  done
fi
if [ -e "$HOME/.local/state/corral/run" ]; then
  echo "has_run_dir=1"
fi
echo "result=ok"
`)
}

// ProbeStateCommand inspects the machine-id specific state directory once mid
// has been resolved (checking tombstone, install.json, clients.json, owned
// state files, and leftover stage-* dirs).
func ProbeStateCommand(stateDir string) string {
	return shellScript(`if [ -e "$ST/removing" ]; then echo "tombstone=1"; fi
if [ -f "$ST/install.json" ] && [ ! -L "$ST/install.json" ]; then echo "has_install=1"; fi
if [ -e "$ST/clients.json" ] || [ -L "$ST/clients.json" ]; then echo "has_clients=1"; fi
if [ -d "$ST" ] && [ ! -L "$ST" ]; then
  for f in meta.json failed.json instance-token corrald.lock op.lock corrald.log corrald.log.1 corrald.sock ops; do
    if [ -e "$ST/$f" ] || [ -L "$ST/$f" ]; then
      echo "has_state_files=1"
      break
    fi
  done
  for d in "$ST"/stage-*; do
    [ -e "$d" ] && echo "stage_dir=$(basename "$d")"
  done
fi
echo "result=ok"
`, "ST", stateDir)
}

// ParseProbe parses ProbeCommand output and computes all canonical host paths.
func ParseProbe(out []byte) (*HostProbe, error) {
	f := ParseKeyValues(out)
	if f["result"] != "ok" {
		return nil, fmt.Errorf("host probe did not complete")
	}
	p := &HostProbe{
		OS:            strings.TrimSpace(f["os"]),
		Machine:       strings.TrimSpace(f["machine"]),
		UID:           strings.TrimSpace(f["uid"]),
		Home:          strings.TrimSpace(f["home"]),
		FreeKB:        -1,
		HomeWritable:  f["home_writable"] == "1",
		HasSymlink:    f["has_symlink"] == "1",
		HasRunDir:     f["has_run_dir"] == "1",
		HasLibFiles:   f["has_lib_files"] == "1",
		CurrentTarget: strings.TrimSpace(f["current_target"]),
	}
	p.Arch = ArchMap[p.Machine]
	if n, err := strconv.ParseInt(strings.TrimSpace(f["free_kb"]), 10, 64); err == nil {
		p.FreeKB = n
	}

	// Collect only strictly validated corrald-<ver>-<rel> version directories
	// (ignoring unrelated directories like corrald-backups) and validated
	// corrald-owned LibDir temp files (.corrald.tmp.*, .README.txt.tmp.*).
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "version_dir="); ok && v != "" {
			if _, _, _, valid := parseVersionDirInfo(v); valid {
				p.Versions = append(p.Versions, v)
			}
		} else if v, ok := strings.CutPrefix(line, "lib_tmp="); ok && v != "" {
			if daemon.IsOwnedLibFileName(v) {
				p.HasLibFiles = true
			}
		}
	}

	// Resolve machine id identically to daemon.ResolveMachineID.
	// VerifiedMachineID is populated ONLY from /etc/machine-id or
	// /var/lib/dbus/machine-id (never from hostname).
	switch {
	case func() bool {
		vmid, ok := daemon.NormalizeVerifiedMachineID(f["etc_mid"])
		if ok {
			p.MachineID = vmid[:12]
			p.MachineIDSrc = daemon.MachineIDSourceEtc
			p.VerifiedMachineID = vmid
		}
		return ok
	}():
	case func() bool {
		vmid, ok := daemon.NormalizeVerifiedMachineID(f["dbus_mid"])
		if ok {
			p.MachineID = vmid[:12]
			p.MachineIDSrc = daemon.MachineIDSourceDbus
			p.VerifiedMachineID = vmid
		}
		return ok
	}():
	case func() bool {
		vmid, ok := daemon.NormalizeVerifiedMachineID(f["mid_raw"])
		if ok {
			p.MachineID = vmid[:12]
			p.MachineIDSrc = f["mid_src"]
			if p.MachineIDSrc == daemon.MachineIDSourceEtc || p.MachineIDSrc == daemon.MachineIDSourceDbus || p.MachineIDSrc == "" {
				p.VerifiedMachineID = vmid
			}
		}
		return ok
	}():
	default:
		host := strings.TrimSpace(f["hostname"])
		if host != "" {
			sum := sha256.Sum256([]byte(host))
			p.MachineID = hex.EncodeToString(sum[:6])
			p.MachineIDSrc = daemon.MachineIDSourceHostname
		}
	}

	if p.Home != "" && strings.HasPrefix(p.Home, "/") && !strings.ContainsAny(p.Home, "\x00\n") && p.MachineID != "" {
		home := strings.TrimRight(p.Home, "/")
		if home == "" {
			home = "/"
		}
		p.LibDir = home + "/.local/lib/corral"
		p.CurrentBin = p.LibDir + "/corrald"
		p.StateRoot = home + "/.local/state/corral/corrald"
		p.StateDir = p.StateRoot + "/" + p.MachineID
		p.InstallJSON = p.StateDir + "/install.json"
		p.MetaJSON = p.StateDir + "/meta.json"
		p.InstanceTokenPath = p.StateDir + "/" + daemon.InstanceTokenFileName
		p.ClientsJSON = p.StateDir + "/clients.json"
		p.FailedJSON = p.StateDir + "/failed.json"
		p.OpsDir = p.StateDir + "/ops"
		p.TombstonePath = p.StateDir + "/removing"
		p.SocketPath = ComputeSocketPath(home, p.UID, p.MachineID)
	}
	return p, nil
}

// ReadMachineIDCommand reads the host's machine identifier from
// /etc/machine-id and /var/lib/dbus/machine-id over the user's own SSH
// connection. Never falls back to hostname: if neither file is readable or
// valid, ParseMachineID returns "".
func ReadMachineIDCommand() string {
	return shellScript(`if [ -r /etc/machine-id ]; then
  echo "etc_mid=$(head -n 1 /etc/machine-id 2>/dev/null | tr -d ' \t\r\n-')"
fi
if [ -r /var/lib/dbus/machine-id ]; then
  echo "dbus_mid=$(head -n 1 /var/lib/dbus/machine-id 2>/dev/null | tr -d ' \t\r\n-')"
fi
echo "result=ok"
`)
}

// ParseMachineID extracts and normalizes the verified machine ID from
// ReadMachineIDCommand output. Returns "" when neither /etc/machine-id nor
// /var/lib/dbus/machine-id produced a valid hex machine identifier.
func ParseMachineID(out []byte) string {
	f := ParseKeyValues(out)
	if f["result"] != "ok" {
		return ""
	}
	if id, ok := daemon.NormalizeVerifiedMachineID(f["etc_mid"]); ok {
		return id
	}
	if id, ok := daemon.NormalizeVerifiedMachineID(f["dbus_mid"]); ok {
		return id
	}
	if id, ok := daemon.NormalizeVerifiedMachineID(f["mid_raw"]); ok {
		return id
	}
	return ""
}

// ComputeSocketPath mirrors daemon.ResolveLayout's socket path computation.
func ComputeSocketPath(home, uid, mid string) string {
	home = strings.TrimRight(home, "/")
	sock := home + "/.local/state/corral/corrald/" + mid + "/corrald.sock"
	if len(sock) <= MaxSocketPath {
		return sock
	}
	sum := sha256.Sum256([]byte(mid + home))
	return fmt.Sprintf("/tmp/corrald-%s-%s/corrald.sock", uid, hex.EncodeToString(sum[:4]))
}

// MkStageCommand safely creates the state directory (0700) and a private stage
// directory (0700) step-by-step, refusing any symlink or foreign-owned component
// along ~/.local/lib/corral and ~/.local/state/corral/corrald/<mid>/stage-<op>.
func MkStageCommand(home, stateDir, stageDir string) string {
	return mkStageCommandWithOptions(home, stateDir, stageDir, false, false)
}

// MkStageForRecoveryCommand creates the normal stage-<op> directory for
// binaryless uninstall recovery. When requireTombstone is true (sole-gateway
// mode), a regular non-symlink removing tombstone must already exist; when
// false (explicit manual remove/delete), an existing tombstone is preserved
// untouched and staging succeeds with or without one.
func MkStageForRecoveryCommand(home, stateDir, stageDir string, requireTombstone bool) string {
	return mkStageCommandWithOptions(home, stateDir, stageDir, true, requireTombstone)
}

func mkStageCommandWithOptions(home, stateDir, stageDir string, forRecovery, requireTombstone bool) string {
	tombCheck := `if [ -e "$ST/removing" ]; then echo "error=removing"; exit 1; fi`
	if forRecovery {
		if requireTombstone {
			tombCheck = `if [ ! -f "$ST/removing" ] || [ -L "$ST/removing" ]; then echo "error=no_tombstone"; exit 1; fi`
		} else {
			tombCheck = ``
		}
	}
	return shellScript(`umask 077
ME=$(id -u)
check_or_mk() {
  p="$1"
  mode="$2"
  if [ -L "$p" ]; then
    echo "error=unsafe_path"
    echo "detail=symlink at $p"
    exit 1
  fi
  if [ -e "$p" ]; then
    if [ ! -d "$p" ]; then
      echo "error=unsafe_path"
      echo "detail=not a directory: $p"
      exit 1
    fi
  else
    mkdir "$p" || { echo "error=mkdir"; exit 1; }
  fi
  if [ -L "$p" ] || [ ! -d "$p" ]; then
    echo "error=unsafe_path"
    exit 1
  fi
  own=$(stat -c %u "$p" 2>/dev/null || echo "")
  if [ -n "$own" ] && [ "$own" != "$ME" ]; then
    echo "error=unsafe_path"
    echo "detail=unexpected owner $own on $p"
    exit 1
  fi
  if [ -n "$mode" ]; then
    chmod "$mode" "$p" || { echo "error=chmod"; exit 1; }
  fi
}
check_existing_dir() {
  p="$1"
  if [ -L "$p" ]; then
    echo "error=unsafe_path"
    echo "detail=symlink at $p"
    exit 1
  fi
  if [ -e "$p" ]; then
    if [ ! -d "$p" ]; then
      echo "error=unsafe_path"
      exit 1
    fi
    own=$(stat -c %u "$p" 2>/dev/null || echo "")
    if [ -n "$own" ] && [ "$own" != "$ME" ]; then
      echo "error=unsafe_path"
      echo "detail=unexpected owner $own on $p"
      exit 1
    fi
  fi
}
H="${HOME_DIR%/}"
check_existing_dir "$H/.local"
check_existing_dir "$H/.local/lib"
check_existing_dir "$H/.local/lib/corral"
check_or_mk "$H/.local" ""
check_or_mk "$H/.local/state" ""
check_or_mk "$H/.local/state/corral" ""
check_or_mk "$H/.local/state/corral/corrald" ""
check_or_mk "$ST" "700"
`+tombCheck+`
check_or_mk "$STAGE" "700"
echo "result=ok"
`, "HOME_DIR", home, "ST", stateDir, "STAGE", stageDir)
}

// CleanStageCommand removes an owned staging directory strictly via a verified
// corrald binary's `clean-stage` subcommand (which takes SharedLock -> OpLock
// and delegates to daemon.RemoveOwned). Never executes an unverified binary and
// never runs shell `rm`: if no verified binary is executable on the host, it
// emits error=no_verified_binary so the stage is reported and left for the next
// verified run.
func CleanStageCommand(primaryBin, fallbackBin, stageDir, opID string) string {
	return CleanStageCommandWithSHA256(primaryBin, fallbackBin, "", stageDir, opID)
}

// CleanStageCommandWithSHA256 runs `clean-stage` via primaryBin (when already
// installed and executable), or via fallbackBin ONLY after enforcing the same
// fail-closed opened-fd SHA-256 pre-exec check against fallbackSHA256.
func CleanStageCommandWithSHA256(primaryBin, fallbackBin, fallbackSHA256, stageDir, opID string) string {
	sha := strings.ToLower(strings.TrimSpace(fallbackSHA256))
	return shellScript(`if [ -n "$PRIMARY" ] && [ -x "$PRIMARY" ]; then
  "$PRIMARY" clean-stage --stage "$STAGE" --op "$OP"
  exit $?
fi
if [ -n "$BIN" ] && [ -x "$BIN" ] && [ -n "${SHA:-}" ]; then
`+verifiedStagedExecPrelude+`"$_exec_bin" clean-stage --stage "$STAGE" --op "$OP"
  rc=$?
  if [ "$_fd3_open" = 1 ]; then exec 3<&-; fi
  exit $rc
fi
echo "error=no_verified_binary"
exit 1
`, "PRIMARY", primaryBin, "BIN", fallbackBin, "SHA", sha, "STAGE", stageDir, "OP", opID)
}

// verifiedStagedExecPrelude verifies $BIN is an owned regular file (never a
// symlink or FIFO), opens it non-blockingly via O_RDWR on fd 4, validates
// /proc/self/fd/4, reopens the exact same inode read-only on fd 3 (preventing
// ETXTBSY on execve), hashes fd 3 with SHA-256 (failing closed with
// error=checksum_unverifiable if /proc/self/fd/0 is unreadable, no hash tool is
// available, or hash output is empty), and sets $_exec_bin=/proc/self/fd/3.
const verifiedStagedExecPrelude = `_exec_bin="$BIN"
_fd3_open=0
if [ -n "${SHA:-}" ]; then
  if [ ! -r /proc/self/fd/0 ]; then
    echo "error=checksum_unverifiable"
    echo "detail=/proc/self/fd/0 is not readable for verified execution"
    exit 1
  fi
  if [ -L "$BIN" ] || [ -p "$BIN" ] || [ ! -f "$BIN" ] || [ ! -O "$BIN" ]; then
    echo "error=checksum_mismatch"
    echo "detail=staged binary missing or replaced before execution"
    exit 1
  fi
  exec 4<>"$BIN" 2>/dev/null || {
    if [ -L "$BIN" ] || [ -p "$BIN" ] || [ ! -f "$BIN" ] || [ ! -O "$BIN" ]; then
      echo "error=checksum_mismatch"
      echo "detail=staged binary missing or replaced before execution"
      exit 1
    fi
    echo "error=stage_missing"
    exit 1
  }
  if [ ! -f /proc/self/fd/4 ] || [ -p /proc/self/fd/4 ] || [ ! -O /proc/self/fd/4 ]; then
    exec 4<&-
    echo "error=checksum_mismatch"
    echo "detail=staged binary is not an owned regular file"
    exit 1
  fi
  exec 3</proc/self/fd/4 || {
    exec 4<&-
    echo "error=checksum_unverifiable"
    echo "detail=failed to reopen verified file descriptor read-only"
    exit 1
  }
  exec 4<&-
  _fd3_open=1
  if [ ! -f /proc/self/fd/3 ] || [ -p /proc/self/fd/3 ] || [ ! -O /proc/self/fd/3 ]; then
    exec 3<&-
    echo "error=checksum_mismatch"
    echo "detail=staged binary is not an owned regular file"
    exit 1
  fi
  _got=""
  if command -v sha256sum >/dev/null 2>&1; then
    _got=$(sha256sum <&3 2>/dev/null | { read -r _h _ && printf '%s' "$_h"; })
  elif command -v shasum >/dev/null 2>&1; then
    _got=$(shasum -a 256 <&3 2>/dev/null | { read -r _h _ && printf '%s' "$_h"; })
  elif command -v python3 >/dev/null 2>&1; then
    _got=$(python3 -I -c 'import hashlib,os; h=hashlib.sha256(); fd=os.dup(0); f=os.fdopen(fd,"rb"); [h.update(c) for c in iter(lambda:f.read(65536),b"")]; print(h.hexdigest())' <&3 2>/dev/null)
  else
    exec 3<&-
    echo "error=checksum_unverifiable"
    echo "detail=no sha256 utility available (sha256sum, shasum, python3)"
    exit 1
  fi
  if [ -z "$_got" ]; then
    exec 3<&-
    echo "error=checksum_unverifiable"
    echo "detail=sha256 verification produced empty output"
    exit 1
  fi
  if [ "$_got" != "$SHA" ]; then
    exec 3<&-
    echo "error=checksum_mismatch"
    echo "detail=staged binary digest changed before execution (got $_got, want $SHA)"
    exit 1
  fi
  _exec_bin=/proc/self/fd/3
fi
`

// SelftestCommand executes `<bin> selftest` and classifies execution failures
// (e.g. noexec / permission denied returning exit 126).
func SelftestCommand(binPath string) string {
	return SelftestCommandWithSHA256(binPath, "")
}

// SelftestCommandWithSHA256 verifies the staged binary on an opened fd against
// expectedSHA256 (when non-empty) and executes `selftest` directly from that fd.
func SelftestCommandWithSHA256(binPath, expectedSHA256 string) string {
	return shellScript(`if [ -L "$BIN" ] || [ -p "$BIN" ] || [ ! -f "$BIN" ] || [ ! -O "$BIN" ]; then
  echo "error=checksum_mismatch"
  echo "detail=staged binary missing or replaced before execution"
  exit 1
fi
chmod 700 "$BIN" || { echo "error=chmod_failed"; exit 1; }
`+verifiedStagedExecPrelude+`"$_exec_bin" selftest
rc=$?
if [ "$_fd3_open" = 1 ]; then exec 3<&-; fi
if [ $rc -eq 126 ]; then
  echo "error=noexec"
  exit 126
fi
exit $rc
`, "BIN", binPath, "SHA", strings.ToLower(strings.TrimSpace(expectedSHA256)))
}

// InstallOptions controls optional mode flags passed to `corrald install`.
// Upgrade and Replace are mutually exclusive.
type InstallOptions struct {
	// Upgrade passes --upgrade so the shared symlink is not switched until hot
	// handoff cutover.
	Upgrade bool
	// Replace passes --replace so the shared symlink, install.json, and
	// README.txt switch to the newly installed version even when its release is
	// lower than the current symlink target.
	Replace bool
	// ExpectedSHA256, when non-empty, verifies the staged binary on an opened fd
	// before executing `install` and passes `--sha256` so `corrald install`
	// verifies the exact copied file descriptor before atomic rename.
	ExpectedSHA256 string
	// OmitSHA256Flag omits `--sha256` from the `corrald install` argv when
	// retrying against an older dist binary that does not recognize `--sha256`.
	// Pre-exec fd SHA-256 verification (via ExpectedSHA256) still runs.
	OmitSHA256Flag bool
}

// InstallCommand executes `<bin> install ...` from the staging directory.
func InstallCommand(binPath, stageDir, opID, gateway, by string, opts InstallOptions) string {
	extra := ""
	if opts.Upgrade {
		extra += " --upgrade"
	}
	if opts.Replace {
		extra += " --replace"
	}
	sha := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	if sha != "" && !opts.OmitSHA256Flag {
		extra += ` --sha256 "$SHA"`
	}
	return shellScript(verifiedStagedExecPrelude+`"$_exec_bin" install --stage "$STAGE" --op "$OP" --gateway "$GW" --by "$BY"`+extra+`
rc=$?
if [ "$_fd3_open" = 1 ]; then exec 3<&-; fi
exit $rc
`, "BIN", binPath, "STAGE", stageDir, "OP", opID, "GW", gateway, "BY", by, "SHA", sha)
}

// InstallForRecoveryCommand places the staged binary into LibDir under
// .corrald-shared.lock -> op.lock without writing install.json or removing the
// removing tombstone, so the subsequent locked `corrald uninstall` can run.
// When gateway is non-empty (sole-gateway recovery), the binary additionally
// validates that the removing tombstone belongs to gateway.
func InstallForRecoveryCommand(binPath, stageDir, opID, gateway string) string {
	return InstallForRecoveryCommandWithSHA256(binPath, stageDir, opID, gateway, "")
}

// InstallForRecoveryCommandWithSHA256 verifies the staged binary on an opened
// fd and passes `--sha256` to `corrald install --for-uninstall-recovery`.
func InstallForRecoveryCommandWithSHA256(binPath, stageDir, opID, gateway, expectedSHA256 string) string {
	return installForRecoveryCommand(binPath, stageDir, opID, gateway, expectedSHA256, false)
}

func installForRecoveryCommand(binPath, stageDir, opID, gateway, expectedSHA256 string, omitSHA256Flag bool) string {
	sha := strings.ToLower(strings.TrimSpace(expectedSHA256))
	extra := ""
	if sha != "" && !omitSHA256Flag {
		extra += ` --sha256 "$SHA"`
	}
	if gateway != "" {
		return shellScript(verifiedStagedExecPrelude+`"$_exec_bin" install --stage "$STAGE" --op "$OP" --gateway "$GW" --for-uninstall-recovery`+extra+`
rc=$?
if [ "$_fd3_open" = 1 ]; then exec 3<&-; fi
exit $rc
`, "BIN", binPath, "STAGE", stageDir, "OP", opID, "GW", gateway, "SHA", sha)
	}
	return shellScript(verifiedStagedExecPrelude+`"$_exec_bin" install --stage "$STAGE" --op "$OP" --for-uninstall-recovery`+extra+`
rc=$?
if [ "$_fd3_open" = 1 ]; then exec 3<&-; fi
exit $rc
`, "BIN", binPath, "STAGE", stageDir, "OP", opID, "SHA", sha)
}

// ServeCommand starts corrald detached via `<bin> serve --gateway <gw>`,
// passing `--tmux <path>` when `command -v tmux` resolves a binary on the host.
// If corrald rejects the discovered tmux path with error=invalid_tmux (e.g.
// untrusted directory), ServeCommand retries without --tmux so the daemon still
// starts cleanly and tmux queries fall back to SSH.
func ServeCommand(binPath, gateway string) string {
	return shellScript(`if [ ! -x "$BIN" ]; then echo "error=not_installed"; exit 1; fi
TMUX_BIN=$(command -v tmux 2>/dev/null || true)
if [ -n "$TMUX_BIN" ]; then
  OUT=$("$BIN" serve --gateway "$GW" --tmux "$TMUX_BIN")
  RC=$?
  if [ $RC -ne 0 ] && printf '%s\n' "$OUT" | grep -q '^error=invalid_tmux$'; then
    "$BIN" serve --gateway "$GW"
    exit $?
  fi
  printf '%s\n' "$OUT"
  exit $RC
fi
"$BIN" serve --gateway "$GW"
`, "BIN", binPath, "GW", gateway)
}

// VersionCommand runs `<bin> version` to inspect an existing installation.
func VersionCommand(binPath string) string {
	return shellScript(`if [ ! -x "$BIN" ]; then echo "error=not_installed"; exit 1; fi
"$BIN" version
`, "BIN", binPath)
}

// ManifestCommand runs `<bin> manifest` to inspect an installed binary's
// declared capability manifest before starting it.
func ManifestCommand(binPath string) string {
	return shellScript(`if [ ! -x "$BIN" ]; then echo "error=not_installed"; exit 1; fi
"$BIN" manifest
`, "BIN", binPath)
}

// StatusCommand runs `<bin> status`.
func StatusCommand(binPath string) string {
	return shellScript(`if [ ! -x "$BIN" ]; then echo "result=ok"; echo "state=not_installed"; exit 0; fi
"$BIN" status
`, "BIN", binPath)
}

// StopCommand runs `<bin> stop`.
func StopCommand(binPath string) string {
	return shellScript(`if [ ! -x "$BIN" ]; then echo "result=ok"; echo "already_stopped=true"; exit 0; fi
"$BIN" stop
`, "BIN", binPath)
}

// UninstallCommand runs `<bin> uninstall [--op <id>]` under the host binary's
// full lock chain (.corrald-shared.lock -> op.lock -> corrald.lock).
// If no binary is present on the host:
//   - when no state dir, corrald lib entries, or last-machine run/ dir remain:
//     reports result=removed;
//   - otherwise reports error=binary_missing (never truncating an existing
//     tombstone or running an unlocked shell deletion), so RunUninstallWithRetry
//     reinstalls the gateway's own corrald into LibDir and runs locked uninstall.
func UninstallCommand(libDir, stateDir, sockPath, opID string) string {
	return uninstallCommandWithOptions(libDir, stateDir, sockPath, opID, "")
}

// UninstallCommandSoleGateway runs host-side uninstall ONLY when soleGateway is
// confirmed as the sole gateway under .corrald-shared.lock -> op.lock ->
// corrald.lock. If no binary is present on the host:
//   - when no state dir, corrald lib entries, or last-machine run/ dir remain:
//     reports result=removed;
//   - when a removing tombstone exists without a binary: reports
//     error=binary_missing_with_tombstone so the gateway reinstalls its own
//     corrald binary into LibDir through the normal locked install path (without
//     starting the daemon) and then runs the normal locked Go uninstall;
//   - otherwise fails closed with error=cannot_verify_exclusivity.
func UninstallCommandSoleGateway(libDir, stateDir, sockPath, opID, soleGateway string) string {
	return uninstallCommandWithOptions(libDir, stateDir, sockPath, opID, soleGateway)
}

func uninstallCommandWithOptions(libDir, stateDir, sockPath, opID, soleGateway string) string {
	_ = sockPath
	execBranch := `if [ -x "$BIN" ]; then
  if [ -n "$OP" ]; then
    "$BIN" uninstall --op "$OP"
  else
    "$BIN" uninstall
  fi
  exit $?
fi`
	missingBranch := `echo "error=binary_missing"
echo "detail=corrald binary missing; requires locked Go recovery"
exit 1`
	if soleGateway != "" {
		execBranch = `if [ -x "$BIN" ]; then
  if [ -n "$OP" ]; then
    "$BIN" uninstall --op "$OP" --only-if-sole-gateway "$GW"
  else
    "$BIN" uninstall --only-if-sole-gateway "$GW"
  fi
  exit $?
fi`
		missingBranch = `if [ -f "$ST/removing" ] && [ ! -L "$ST/removing" ]; then
  echo "error=binary_missing_with_tombstone"
  echo "detail=corrald binary missing while removing tombstone exists; requires locked Go recovery"
  exit 1
fi
if { [ -f "$ST/install.json" ] && [ ! -L "$ST/install.json" ]; } || { [ -f "$ST/clients.json" ] && [ ! -L "$ST/clients.json" ]; }; then
  echo "error=binary_missing"
  echo "detail=corrald binary missing while install/clients metadata exists; requires locked Go recovery"
  exit 1
fi

echo "error=cannot_verify_exclusivity"
echo "detail=corrald binary missing; cannot safely verify sole-gateway uninstall"
exit 1`
	}
	return shellScript(`is_ver_dir() {
  case "$1" in
    corrald-*-*)
      _rest=${1#corrald-}
      _rel=${_rest##*-}
      _ver=${_rest%-*}
      [ -n "$_ver" ] && [ -n "$_rel" ] || return 1
      [ "${#_ver}" -le 128 ] || return 1
      case "$_rel" in *[!0-9]*) return 1 ;; esac
      case "$_ver" in *..*|*[!A-Za-z0-9._+-]*) return 1 ;; esac
      # Match daemon.ParseVersionDirName's exact release overflow bound
      # (rel > (1<<62)/10 -> max accepted release is 4611686018427387909).
      _rel_nz=$(printf '%s' "$_rel" | sed 's/^0*//')
      [ -z "$_rel_nz" ] && _rel_nz=0
      if [ "${#_rel_nz}" -gt 19 ]; then
        return 1
      fi
      if [ "${#_rel_nz}" -eq 19 ]; then
        awk -v r="$_rel_nz" 'BEGIN { exit (r <= "4611686018427387909" ? 0 : 1) }' || return 1
      fi
      return 0
      ;;
  esac
  return 1
}

BIN="$L/corrald"
if [ ! -x "$BIN" ]; then
  for cand in "$L"/corrald-*/corrald; do
    [ -e "$cand" ] || continue
    _pdir=$(dirname -- "$cand")
    [ -L "$_pdir" ] && continue
    _dir=$(basename -- "$_pdir")
    if is_ver_dir "$_dir" && [ -x "$cand" ] && [ ! -L "$cand" ]; then BIN="$cand"; break; fi
  done
fi
`+execBranch+`

has_lib_entries() {
  [ -L "$L" ] && return 0
  [ ! -e "$L" ] && return 1
  [ ! -d "$L" ] && return 0
  _entries=$(ls -A -- "$L" 2>/dev/null) || return 0
  [ -n "$_entries" ] && return 0
  return 1
}

st_root=$(dirname -- "$ST")
run_dir="$(dirname -- "$st_root")/run"
other_machine=0
if [ -d "$st_root" ]; then
  for m in "$st_root"/*; do
    [ -d "$m" ] || continue
    [ "$m" = "$ST" ] && continue
    if [ -e "$m/install.json" ]; then other_machine=1; break; fi
  done
fi

if [ ! -e "$ST" ] && [ ! -L "$ST" ] && ! has_lib_entries && { [ "$other_machine" -ne 0 ] || { [ ! -e "$run_dir" ] && [ ! -L "$run_dir" ]; }; }; then
  echo "result=removed"
  exit 0
fi

`+missingBranch+`
`, "L", libDir, "ST", stateDir, "OP", opID, "GW", soleGateway)
}

// StartCandidate describes the single authoritative binary chosen by
// SelectStartBinary to launch via `corrald serve`.
type StartCandidate struct {
	Path      string // absolute binary path on the host
	Version   string // parsed version (e.g. "0.3.2") when known
	Release   int64  // parsed release (> 0) when known
	RelTarget string // relative target under libDir (e.g. "corrald-0.3.2-2000/corrald")
}

// StartSelectOptions configures SelectStartBinary.
type StartSelectOptions struct {
	// Rollback allows selecting a version lower than the shared symlink target
	// (e.g. post-update rollback or explicit replace). Failed releases are
	// still strictly excluded.
	Rollback bool
	// BelowRelease, when > 0 in Rollback mode, restricts selection to installed
	// non-failed releases strictly lower than BelowRelease (computing the
	// rollback target dynamically from host state rather than pre-storing one).
	BelowRelease int64
	// PreferredTarget (e.g. "corrald-0.3.1-1000/corrald") is used only for
	// explicit replace mode where a specific version directory is requested.
	PreferredTarget string
}

// parseVersionDirInfo delegates strictly to daemon.ParseVersionDirName so
// gateway and daemon share the exact single version-directory rule.
func parseVersionDirInfo(name string) (ver string, rel int64, relTarget string, ok bool) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "/\\\x00") {
		return "", 0, "", false
	}
	v, r, valid := daemon.ParseVersionDirName(name)
	if !valid || r <= 0 {
		return "", 0, "", false
	}
	return v, r, name + "/corrald", true
}

// parseSymlinkTargetInLibDir validates that a shared symlink target points
// strictly to a versioned binary `<dir>/corrald` directly inside libDir
// (rejecting relative traversal like "../outside/..." or absolute paths outside
// libDir).
func parseSymlinkTargetInLibDir(libDir, target string) (ver string, rel int64, relTarget string, ok bool) {
	target = strings.TrimSpace(target)
	if target == "" || strings.ContainsAny(target, "\x00\\") {
		return "", 0, "", false
	}
	if strings.HasPrefix(target, "/") {
		cleanLib := strings.TrimRight(strings.TrimSpace(libDir), "/")
		if cleanLib == "" || !strings.HasPrefix(target, cleanLib+"/") {
			return "", 0, "", false
		}
		target = strings.TrimPrefix(target, cleanLib+"/")
	}
	// Strip optional leading "./" once.
	target = strings.TrimPrefix(target, "./")
	if !strings.HasSuffix(target, "/corrald") {
		return "", 0, "", false
	}
	dir := strings.TrimSuffix(target, "/corrald")
	return parseVersionDirInfo(dir)
}

// SelectStartBinary is the single authoritative selector for deciding which
// corrald binary to start on a host (first start, auto-restart, retry,
// cold-start update, and rollback).
//
// Invariants:
//  1. ALWAYS returns the immutable versioned binary path inside
//     `<libDir>/corrald-<ver>-<rel>/corrald`, NEVER the mutable shared symlink
//     path (`probe.CurrentBin`), preventing an NFS peer from mutating the
//     symlink target between selection and execution.
//  2. Only selects candidates whose version directory actually exists in
//     `probe.Versions` inside `probe.LibDir`. A symlink target outside `LibDir`
//     or pointing to a missing version directory is treated as non-existent
//     (never selected and never blacklisted).
//  3. Never selects any release present in failedReleases.
//  4. In normal mode (!opts.Rollback), never selects a version lower than a
//     valid, existing, non-failed shared symlink target.
//  5. In rollback mode (opts.Rollback), selects opts.PreferredTarget if present
//     in `probe.Versions` and not failed, otherwise the highest installed
//     non-failed release (strictly `< opts.BelowRelease` when `BelowRelease > 0`).
//  6. Returns ok=false if no eligible non-failed versioned binary exists.
func SelectStartBinary(probe *HostProbe, failedReleases []int64, opts StartSelectOptions) (StartCandidate, bool) {
	if probe == nil || probe.LibDir == "" {
		return StartCandidate{}, false
	}
	failed := make(map[int64]bool, len(failedReleases))
	for _, fr := range failedReleases {
		if fr > 0 {
			failed[fr] = true
		}
	}

	var installed []StartCandidate
	for _, dir := range probe.Versions {
		ver, rel, relTarget, ok := parseVersionDirInfo(dir)
		if !ok {
			continue
		}
		installed = append(installed, StartCandidate{
			Path:      probe.LibDir + "/" + relTarget,
			Version:   ver,
			Release:   rel,
			RelTarget: relTarget,
		})
	}

	highestNonFailed := func(minRel, belowRel int64) (StartCandidate, bool) {
		var best StartCandidate
		found := false
		for _, c := range installed {
			if failed[c.Release] || c.Release < minRel {
				continue
			}
			if belowRel > 0 && c.Release >= belowRel {
				continue
			}
			if !found || c.Release > best.Release {
				best = c
				found = true
			}
		}
		return best, found
	}

	if opts.Rollback {
		if opts.PreferredTarget != "" {
			if _, prefRel, prefRelTarget, ok := parseSymlinkTargetInLibDir(probe.LibDir, opts.PreferredTarget); ok && !failed[prefRel] && (opts.BelowRelease <= 0 || prefRel < opts.BelowRelease) {
				for _, c := range installed {
					if c.RelTarget == prefRelTarget {
						return c, true
					}
				}
			}
		}
		return highestNonFailed(1, opts.BelowRelease)
	}

	// Normal mode: resolve the shared symlink target strictly within LibDir and
	// verify that the target version directory actually exists in probe.Versions.
	// Targets outside LibDir or missing from LibDir are treated as non-existent.
	_, curRel, curRelTarget, hasCur := parseSymlinkTargetInLibDir(probe.LibDir, probe.CurrentTarget)
	if probe.HasSymlink && hasCur {
		if !failed[curRel] {
			for _, c := range installed {
				if c.RelTarget == curRelTarget {
					return c, true
				}
			}
			// Target version directory does not exist in LibDir: fall through
			// to select from remaining healthy installed versions.
		} else {
			// Shared symlink points to a blacklisted release: prefer any non-failed
			// version >= curRel first, then fall back to the highest non-failed
			// installed version (NFS post-rollback case).
			if best, ok := highestNonFailed(curRel, 0); ok {
				return best, true
			}
			return highestNonFailed(1, 0)
		}
	}

	return highestNonFailed(1, 0)
}

// FriendlyOSName maps uname -s output to user-facing OS names for failure text.
func FriendlyOSName(unameOS string) string {
	switch strings.ToLower(strings.TrimSpace(unameOS)) {
	case "darwin":
		return "macOS"
	case "freebsd":
		return "FreeBSD"
	case "openbsd":
		return "OpenBSD"
	case "netbsd":
		return "NetBSD"
	default:
		return strings.TrimSpace(unameOS)
	}
}
