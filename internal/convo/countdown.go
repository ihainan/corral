package convo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

const (
	countdownWS   = `(?:[ \t]+|[ \t]*\r?\n[ \t]*)`
	countdownWS0  = `(?:[ \t]*|[ \t]*\r?\n[ \t]*)`
	countdownTime = `(?:[0-9]+(?::[0-9][0-9])+|[0-9]+[ \t]*[hms](?:` + countdownWS0 + `[0-9]+[ \t]*[hms])*|about` + countdownWS + `[0-9]+` + countdownWS + `(?:minute|second)s?)`
	// Maximum countdown seconds accepted (24h sanity cap, guards against overflow).
	maxCountdownSecs = 86400
	// Maximum number of lines a single wrapped countdown sentence may span.
	maxCountdownLines = 16
)

var (
	countdownLeadRe = regexp.MustCompile(`^[ \t]*(?:⚠[ \t]*)?Claude(?:[ \t\r]|$)`)
	countdownSentRe = regexp.MustCompile(
		`^([ \t]*)(⚠[ \t]*)?Claude` + countdownWS +
			`Code` + countdownWS +
			`will` + countdownWS +
			`automatically` + countdownWS +
			`(deny|block)` + countdownWS +
			`this` + countdownWS +
			`request` + countdownWS +
			`in` + countdownWS +
			`(` + countdownTime + `),` + countdownWS +
			`to` + countdownWS +
			`avoid` + countdownWS +
			`(blocking` + countdownWS + `progress` + countdownWS + `on|holding` + countdownWS + `up)` + countdownWS +
			`an` + countdownWS +
			`unattended` + countdownWS +
			`session(\.?)[ \t]*\r?\n`,
	)
	countdownHMSPartRe = regexp.MustCompile(`[0-9]+[ \t]*[hms]`)
	countdownWSRunRe   = regexp.MustCompile(`[ \t\r\n]+`)
)

// CountdownInfo holds the parsed countdown metadata and masked screen digest
// for a steady-normalized terminal screen containing exactly one complete
// Claude Code auto-deny/auto-block countdown sentence.
type CountdownInfo struct {
	MaskedDigest string
	Secs         int
	Step         int // granularity in seconds: 60 for "about N minute(s)", 1 otherwise
}

// MaskSteadyCountdown inspects a steadyScreen-normalized byte slice for
// Claude Code's complete auto-deny / auto-block countdown sentence.
//
// Rules (kept byte-for-byte identical with host-side countdownAwk):
//   - Only matches the complete sentence anchored at line start and line end
//     (optional leading indent, optional "⚠", optional trailing ".").
//   - Allows Ink word-wrapping (single newline + indentation between words),
//     but never across a blank line.
//   - Requires exact uniqueness across the entire screen (hits == 1); 0 or >=2
//     matches return ok=false so callers fall back to strict screen matching.
//   - Replaces only the matched sentence with its canonical single-line form
//     (time string replaced with "<CD>", preserving indent, "⚠", verb, reason,
//     and trailing "."); all other lines on the screen stay untouched byte-for-byte.
func MaskSteadyCountdown(steady []byte) (masked []byte, secs, step int, ok bool) {
	if len(steady) == 0 {
		return nil, 0, 0, false
	}
	trimmed := bytes.TrimSuffix(steady, []byte("\n"))
	lines := bytes.Split(trimmed, []byte("\n"))
	n := len(lines)

	hits := 0
	hitStart, hitEnd := -1, -1
	var hitRep []byte
	var hitSecs, hitStep int

	for i := 0; i < n; i++ {
		if !countdownLeadRe.Match(lines[i]) {
			continue
		}
		lim := i + maxCountdownLines
		if lim > n {
			lim = n
		}
		var cb bytes.Buffer
		for j := i; j < lim; j++ {
			cb.Write(lines[j])
			cb.WriteByte('\n')
		}
		chunk := cb.Bytes()
		m := countdownSentRe.FindSubmatchIndex(chunk)
		if m == nil {
			continue
		}
		fullMatch := chunk[m[0]:m[1]]
		tstr := string(chunk[m[8]:m[9]])
		s, st, valid := parseCountdownTime(tstr)
		if !valid {
			continue
		}
		span := bytes.Count(fullMatch, []byte("\n"))
		end := i + span - 1
		hits++
		if hits > 1 {
			return nil, 0, 0, false
		}
		lead := string(chunk[m[2]:m[3]])
		hasWarn := m[4] >= 0 && m[5] > m[4]
		verb := string(chunk[m[6]:m[7]])
		reasonRaw := string(chunk[m[10]:m[11]])
		reason := "blocking progress on"
		if strings.HasPrefix(reasonRaw, "holding") {
			reason = "holding up"
		}
		hasDot := m[12] >= 0 && m[13] > m[12]

		var rep strings.Builder
		rep.WriteString(lead)
		if hasWarn {
			rep.WriteString("⚠ ")
		}
		rep.WriteString("Claude Code will automatically ")
		rep.WriteString(verb)
		rep.WriteString(" this request in <CD>, to avoid ")
		rep.WriteString(reason)
		rep.WriteString(" an unattended session")
		if hasDot {
			rep.WriteByte('.')
		}

		hitStart, hitEnd = i, end
		hitRep = []byte(rep.String())
		hitSecs, hitStep = s, st
		i = end
	}

	if hits != 1 {
		return nil, 0, 0, false
	}

	var out bytes.Buffer
	out.Grow(len(steady))
	for i := 0; i < n; i++ {
		if i == hitStart {
			out.Write(hitRep)
			out.WriteByte('\n')
			i = hitEnd
			continue
		}
		out.Write(lines[i])
		out.WriteByte('\n')
	}
	return out.Bytes(), hitSecs, hitStep, true
}

// SteadyCountdownInfo computes CountdownInfo from steadyScreen-normalized bytes.
func SteadyCountdownInfo(steady []byte) (CountdownInfo, bool) {
	masked, secs, step, ok := MaskSteadyCountdown(steady)
	if !ok {
		return CountdownInfo{}, false
	}
	sum := sha256.Sum256(masked)
	return CountdownInfo{
		MaskedDigest: hex.EncodeToString(sum[:]),
		Secs:         secs,
		Step:         step,
	}, true
}

func parseCountdownTime(t string) (secs, step int, ok bool) {
	if strings.HasPrefix(t, "about") {
		parts := countdownWSRunRe.Split(strings.TrimSpace(t), -1)
		if len(parts) != 3 || len(parts[1]) > 6 {
			return 0, 0, false
		}
		n, err := strconv.Atoi(parts[1])
		if err != nil || n < 0 {
			return 0, 0, false
		}
		if strings.HasPrefix(parts[2], "minute") {
			secs = n * 60
			step = 60
		} else if strings.HasPrefix(parts[2], "second") {
			secs = n
			step = 1
		} else {
			return 0, 0, false
		}
		if secs > maxCountdownSecs {
			return 0, 0, false
		}
		return secs, step, true
	}
	if strings.Contains(t, ":") {
		parts := strings.Split(t, ":")
		secs = 0
		for _, p := range parts {
			if len(p) == 0 || len(p) > 6 {
				return 0, 0, false
			}
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 {
				return 0, 0, false
			}
			secs = secs*60 + n
			if secs > maxCountdownSecs {
				return 0, 0, false
			}
		}
		return secs, 1, true
	}
	parts := countdownHMSPartRe.FindAllString(t, -1)
	if len(parts) == 0 {
		return 0, 0, false
	}
	secs = 0
	for _, tok := range parts {
		u := tok[len(tok)-1]
		numStr := strings.TrimSpace(tok[:len(tok)-1])
		if len(numStr) == 0 || len(numStr) > 6 {
			return 0, 0, false
		}
		n, err := strconv.Atoi(numStr)
		if err != nil || n < 0 {
			return 0, 0, false
		}
		mul := 1
		switch u {
		case 'h':
			mul = 3600
		case 'm':
			mul = 60
		case 's':
			mul = 1
		default:
			return 0, 0, false
		}
		secs += n * mul
		if secs > maxCountdownSecs {
			return 0, 0, false
		}
	}
	return secs, 1, true
}
