package web

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/ihainan/corral/internal/sftplite"
)

// piSessionFileRe matches pi coding agent's session log filenames:
// `<ISO timestamp with : and . replaced by ->_<uuid>.jsonl`, e.g.
// `2026-12-01T19-19-20-330Z_01a2330c-1809-71e1-b539-ce05b62175f9.jsonl`.
var piSessionFileRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}-[0-9]{2}-[0-9]{2}(?:-[0-9]{1,9})?Z_([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.jsonl$`)

// piLogFileOK reports whether l is a clean pi session filename whose embedded
// UUID matches sid.
func piLogFileOK(l, sid string) bool {
	base := path.Base(l)
	m := piSessionFileRe.FindStringSubmatch(base)
	return m != nil && strings.EqualFold(m[1], sid)
}

// isPiAgent reports whether a herdr/pane agent name identifies pi.
func isPiAgent(name string) bool {
	s := strings.ToLower(strings.TrimSpace(name))
	return s == "pi" || strings.HasPrefix(s, "pi-") || strings.HasPrefix(s, "pi_")
}

// piLstatSafe verifies before every pi SFTP read that the target session file
// itself and every directory component below the user's home directory (or
// below the sessions directory when home is prefixed differently) is a real
// non-symlink directory/regular file. It returns the Lstat FileInfo of p.
func piLstatSafe(c *sftplite.Client, p string) (os.FileInfo, error) {
	if p == "" || !strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\x00') || path.Clean(p) != p {
		return nil, fmt.Errorf("unsafe pi session path: %w", fs.ErrPermission)
	}
	// Collect intermediate directories to Lstat from top to bottom.
	var dirs []string
	home, herr := c.Getwd()
	if herr == nil && home != "" && strings.HasPrefix(home, "/") {
		home = path.Clean(home)
	} else {
		home = ""
	}
	parent := path.Dir(p)
	switch {
	case home != "" && home != "/" && (parent == home || strings.HasPrefix(parent, home+"/")):
		if parent != home {
			rel := strings.TrimPrefix(parent, home+"/")
			cur := home
			for _, seg := range strings.Split(rel, "/") {
				if seg == "" {
					continue
				}
				cur += "/" + seg
				dirs = append(dirs, cur)
			}
		}
	case strings.Contains(p, "/sessions/"):
		idx := strings.Index(p, "/sessions/")
		base := p[:idx+len("/sessions")]
		dirs = append(dirs, base)
		if parent != base && strings.HasPrefix(parent, base+"/") {
			rel := strings.TrimPrefix(parent, base+"/")
			cur := base
			for _, seg := range strings.Split(rel, "/") {
				if seg == "" {
					continue
				}
				cur += "/" + seg
				dirs = append(dirs, cur)
			}
		}
	default:
		if parent != "/" {
			dirs = append(dirs, parent)
		}
	}
	for _, d := range dirs {
		di, err := c.Lstat(d)
		if err != nil {
			return nil, err
		}
		if di.Mode()&fs.ModeSymlink != 0 || !di.IsDir() {
			return nil, fmt.Errorf("pi session directory %q is a symlink or not a directory: %w", d, fs.ErrPermission)
		}
	}
	fi, err := c.Lstat(p)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("pi session file %q is a symlink or not a regular file: %w", p, fs.ErrPermission)
	}
	return fi, nil
}

// piFdsSh holds the POSIX shell helpers used by convoLocateWith to recognize
// pi processes and safely locate their session files.
//
// Process identification: /proc/PID/comm == "pi" AND basename(/proc/PID/exe)
// (after stripping " (deleted)") is "node", "bun", or "pi".
//
// Session directory resolution priority:
//  1. PI_CODING_AGENT_SESSION_DIR env (flat, filtered by header cwd)
//  2. <agentDir>/settings.json "sessionDir" key (flat, filtered by header cwd)
//  3. <agentDir>/sessions/--<encoded-cwd>-- (per-project subdir)
//
// where <agentDir> is PI_CODING_AGENT_DIR env or ~/.pi/agent.
// CLI --session-dir cannot be observed because pi rewrites /proc/PID/cmdline
// to "pi".
//
// Path security: only regular non-symlink files owned by the user strictly
// under $HOME, with no symlinks along the path under $HOME, and filenames
// matching <timestamp>_<uuid>.jsonl.
const piFdsSh = `
pi_exe_ok() {
  _pe=$(readlink "$1/exe" 2>/dev/null) || return 1
  _pe=${_pe% (deleted)}
  case ${_pe##*/} in node|bun|pi) return 0;; esac
  return 1
}
pi_norm_path() { # raw cwd home -> pnorm
  pnorm=
  _pr=$1 _pc=$2 _ph=$3
  case $_pr in ''|*"$nl"*|*'	'*|*` + "\x01" + `*|*` + "\x1f" + `*) return 1;; esac
  case $_pr in
  '~') _pr=$_ph;;
  '~/'*) _pr="$_ph/${_pr#\~/}";;
  /*) ;;
  *)
    case $_pc in
    /*) _pr="$_pc/$_pr";;
    *) return 1;;
    esac ;;
  esac
  while :; do
    case $_pr in
    *//*) _pr=$(printf '%s' "$_pr" | sed 's|//*|/|g'); break;;
    *) break;;
    esac
  done
  while [ "$_pr" != / ] && [ "${_pr%/}" != "$_pr" ]; do _pr=${_pr%/}; done
  case "/$_pr/" in */../*|*/./*) return 1;; esac
  pnorm=$_pr
  return 0
}
pi_safe_under_home() { # path home want_dir(1|0)
  _ps=$1 _ph=$2 _pd=$3
  while [ "$_ph" != / ] && [ "${_ph%/}" != "$_ph" ]; do _ph=${_ph%/}; done
  [ -n "$_ph" ] || return 1
  case $_ps in
  "$_ph"/*) ;;
  *) return 1;;
  esac
  _prel=${_ps#"$_ph"/}
  [ -n "$_prel" ] || return 1
  _pcur=$_ph
  _poifs=$IFS; IFS=/; set -f; set -- $_prel; set +f; IFS=$_poifs
  for _pseg in "$@"; do
    case $_pseg in ''|.|..) return 1;; esac
    _pcur="$_pcur/$_pseg"
    [ ! -L "$_pcur" ] || return 1
  done
  if [ "$_pd" = 1 ]; then
    [ -d "$_ps" ] && [ -O "$_ps" ]
  else
    [ -f "$_ps" ] && [ -O "$_ps" ]
  fi
}
pi_proj_dir() { # cwd -> pdir
  _pc=$1
  while [ "$_pc" != / ] && [ "${_pc%/}" != "$_pc" ]; do _pc=${_pc%/}; done
  case $_pc in /*|\\*) _pc=${_pc#?};; esac
  _pc=$(printf '%s' "$_pc" | sed 's|[/\:]|-|g')
  pdir="--${_pc}--"
}
pi_file_sid() { # path -> pisid
  pisid=
  _pb=${1##*/}
  case $_pb in
  *[!A-Za-z0-9._-]*) return 1;;
  [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]-[0-9][0-9]-[0-9][0-9]*Z_????????-????-????-????-????????????.jsonl)
    _pts=${_pb%%_*}
    _pid=${_pb#*_}; _pid=${_pid%.jsonl}
    _pfrac=${_pts#????-??-??T??-??-??}
    case $_pfrac in
    Z) ;;
    -[0-9]Z|-[0-9][0-9]Z|-[0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z) ;;
    *) return 1;;
    esac
    case $_pid in
    *[!0123456789abcdefABCDEF-]*) return 1;;
    ????????-????-????-????-????????????)
      _p1=${_pid%%-*}; _pr=${_pid#*-}
      _p2=${_pr%%-*}; _pr=${_pr#*-}
      _p3=${_pr%%-*}; _pr=${_pr#*-}
      _p4=${_pr%%-*}; _p5=${_pr#*-}
      case "$_p1/$_p2/$_p3/$_p4/$_p5" in
      *-*) return 1;;
      ????????/????/????/????/????????????) pisid=$_pid; return 0;;
      esac ;;
    esac ;;
  esac
  return 1
}
pi_header_cwd() { # file -> hcwd
  hcwd=
  c=$(head -n 1 "$1" 2>/dev/null | head -c 8192 | tr -d '\r\n')
  json_str type; [ "$v" = session ] || return 1
  json_str cwd; hcwd=$v
  while [ "$hcwd" != / ] && [ "${hcwd%/}" != "$hcwd" ]; do hcwd=${hcwd%/}; done
  [ -n "$hcwd" ]
}
pi_settings_session_dir() { # agentDir cwd home -> psdir
  psdir=
  _psf="$1/settings.json"
  pi_safe_under_home "$_psf" "$3" 0 || return 1
  c=$(head -c 65536 "$_psf" 2>/dev/null | tr '\r\n\t' '   ')
  json_str sessionDir
  [ -n "$v" ] || return 1
  case $v in *\\*) return 1;; esac
  pi_norm_path "$v" "$2" "$3" || return 1
  psdir=$pnorm
}
pi_resolve_dir() { # procdir cwd -> psessdir pflat
  psessdir= pflat=0
  _penv=$(tr '\0\n' '\n\001' <"$1/environ" 2>/dev/null | grep -E '^(PI_CODING_AGENT_SESSION_DIR|PI_CODING_AGENT_DIR)=' | head -c 4096)
  _psenv= _paenv=
  while IFS= read -r _pl; do
    case $_pl in
    PI_CODING_AGENT_SESSION_DIR=*) [ -z "$_psenv" ] && _psenv=${_pl#PI_CODING_AGENT_SESSION_DIR=};;
    PI_CODING_AGENT_DIR=*) [ -z "$_paenv" ] && _paenv=${_pl#PI_CODING_AGENT_DIR=};;
    esac
  done <<CORRAL_PI_ENV
$_penv
CORRAL_PI_ENV
  _phome=$HOME
  while [ "$_phome" != / ] && [ "${_phome%/}" != "$_phome" ]; do _phome=${_phome%/}; done
  if [ -n "$_psenv" ]; then
    if pi_norm_path "$_psenv" "$2" "$_phome"; then
      psessdir=$pnorm pflat=1
    fi
    return 0
  fi
  _padir="$_phome/.pi/agent"
  if [ -n "$_paenv" ]; then
    if pi_norm_path "$_paenv" "$2" "$_phome"; then
      _padir=$pnorm
    else
      return 0
    fi
  fi
  if pi_settings_session_dir "$_padir" "$2" "$_phome"; then
    psessdir=$psdir pflat=1
    return 0
  fi
  [ -n "$2" ] || return 0
  pi_proj_dir "$2"
  psessdir="$_padir/sessions/$pdir" pflat=0
}
pi_newest_file() { # sessDir flat cwd home -> pbestf pbestsid pbestms
  pbestf= pbestsid= pbestms=
  pi_safe_under_home "$1" "$4" 1 || return 0
  _pbests=0 _pbestm=0 _pbestb=
  _pncwd=$3
  while [ "$_pncwd" != / ] && [ "${_pncwd%/}" != "$_pncwd" ]; do _pncwd=${_pncwd%/}; done
  for _pf in "$1"/*.jsonl; do
    [ ! -L "$_pf" ] && [ -f "$_pf" ] && [ -O "$_pf" ] || continue
    pi_file_sid "$_pf" || continue
    pi_header_cwd "$_pf" || continue
    [ "$hcwd" = "$_pncwd" ] || continue
    _pstat=$(stat -c '%Y %y' "$_pf" 2>/dev/null) || continue
    _psec=${_pstat%% *}
    case $_psec in ''|*[!0-9]*) continue;; esac
    _pms=000
    case $_pstat in *.*)
      _pfr=${_pstat#*.}; _pfr=${_pfr%%[!0-9]*}000
      _prst=${_pfr#???}
      _pms=${_pfr%"$_prst"}
    ;; esac
    _pms1="1$_pms"
    _pbname=${_pf##*/}
    _ptake=0
    if [ -z "$pbestf" ] || [ "$_psec" -gt "$_pbests" ]; then
      _ptake=1
    elif [ "$_psec" -eq "$_pbests" ] && [ "$_pms1" -gt "$_pbestm" ]; then
      _ptake=1
    elif [ "$_psec" -eq "$_pbests" ] && [ "$_pms1" -eq "$_pbestm" ]; then
      if [ "$(printf '%s\n%s\n' "$_pbname" "$_pbestb" | LC_ALL=C sort | tail -n 1)" = "$_pbname" ]; then
        _ptake=1
      fi
    fi
    if [ "$_ptake" = 1 ]; then
      pbestf=$_pf pbestsid=$pisid _pbests=$_psec _pbestm=$_pms1 pbestms="${_psec}${_pms}" _pbestb=$_pbname
    fi
  done
}
`

// piLocateSh is the locating script's part for pi: resolves each pi process's
// session directory, detects when multiple pi processes share the same session
// directory (emitting via=ambiguous), and otherwise picks the newest valid
// session file (emitting via=mtime:<ms> so Go compares against proc start).
const piLocateSh = `
if [ -n "$pis" ]; then
  _us=$(printf '\037')
  _pi_rows=
  for d in $pis; do
    pid=${d#/proc/}
    stat_of "$pid" || continue
    link_of "$d/cwd" 1024; _pcwd=$l
    case $_pcwd in *"$_us"*) _pcwd=;; esac
    _pncwd=$_pcwd
    while [ "$_pncwd" != / ] && [ "${_pncwd%/}" != "$_pncwd" ]; do _pncwd=${_pncwd%/}; done
    pi_resolve_dir "$d" "$_pncwd"
    _pbucket=
    if [ -n "$psessdir" ]; then
      if [ "$pflat" = 1 ]; then
        _pbucket="${psessdir}|${_pncwd}"
      else
        _pbucket="$psessdir"
      fi
    fi
    _pi_rows="${_pi_rows}${pid}${_us}${st}${_us}${fg}${_us}${_pncwd}${_us}${psessdir}${_us}${pflat}${_us}${_pbucket}${_us}x${nl}"
  done
  _phome=$HOME
  while [ "$_phome" != / ] && [ "${_phome%/}" != "$_phome" ]; do _phome=${_phome%/}; done
  while IFS="$_us" read -r _ppid _pst _pfg _pcwd _pdir _pflat _pbucket _px; do
    [ -n "$_ppid" ] || continue
    _pcnt=0
    if [ -n "$_pbucket" ]; then
      while IFS="$_us" read -r _qpid _qst _qfg _qcwd _qdir _qflat _qbucket _qx; do
        [ "$_qbucket" = "$_pbucket" ] && _pcnt=$((_pcnt + 1))
      done <<CORRAL_PI_CNT
$_pi_rows
CORRAL_PI_CNT
    fi
    if [ "$_pcnt" -gt 1 ]; then
      rec "$_ppid" "$_pst" "$_pfg" "$_pst" 00000000-0000-0000-0000-000000000000 "" pi ambiguous
    else
      pbestf= pbestsid= pbestms=
      [ -n "$_pdir" ] && pi_newest_file "$_pdir" "$_pflat" "$_pcwd" "$_phome"
      if [ -n "$pbestf" ] && [ -n "$pbestsid" ]; then
        rec "$_ppid" "$_pst" "$_pfg" "$_pst" "$pbestsid" "$pbestf" pi "mtime:$pbestms"
      else
        rec "$_ppid" "$_pst" "$_pfg" "$_pst" 00000000-0000-0000-0000-000000000000 "" pi
      fi
    fi
  done <<CORRAL_PI_ROWS
$_pi_rows
CORRAL_PI_ROWS
fi
`
