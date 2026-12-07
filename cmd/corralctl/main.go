// Command corralctl is the CLI client for Corral's /api/v1 personal access token API.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

var patTokenRe = regexp.MustCompile(`crl_[A-Za-z0-9]+`)

var (
	version = "dev"
	commit  = "unknown"
)

// Exit codes for wait and general CLI failures.
const (
	exitOK      = 0
	exitError   = 1
	exitBlocked = 2
	exitExited  = 3
	exitTimeout = 124
)

type cliConfig struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

type apiErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

type v1Me struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Token       struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		Prefix string `json:"prefix"`
		Scope  string `json:"scope"`
	} `json:"token"`
}

type v1Host struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	Persistence string `json:"persistence"`
}

type v1Pane struct {
	PaneID      string `json:"pane_id"`
	Agent       string `json:"agent"`
	Status      string `json:"status"`
	Title       string `json:"title"`
	Cwd         string `json:"cwd"`
	Workspace   string `json:"workspace"`
	Label       string `json:"label"`
	WaitKind    string `json:"wait_kind"`
	Interrupted bool   `json:"interrupted"`
}

type v1Session struct {
	ID          string   `json:"id"`
	HostID      int64    `json:"host_id"`
	HostName    string   `json:"host_name"`
	State       string   `json:"state"`
	Persistence string   `json:"persistence"`
	MuxSession  string   `json:"mux_session"`
	DisplayName string   `json:"display_name"`
	Title       string   `json:"title"`
	Panes       []v1Pane `json:"panes"`
}

type v1ConvoTool struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Done   bool   `json:"done"`
	Error  bool   `json:"error"`
	Result string `json:"result"`
}

type v1ConvoPart struct {
	Kind     string       `json:"kind"`
	Text     string       `json:"text"`
	Tool     *v1ConvoTool `json:"tool"`
	Event    string       `json:"event"`
	Trouble  string       `json:"trouble"`
	Output   string       `json:"output"`
	Error    string       `json:"error"`
	ExitCode *int         `json:"exit_code"`
}

type v1ConvoEntry struct {
	Seq   int           `json:"seq"`
	Role  string        `json:"role"`
	Time  string        `json:"ts"`
	Parts []v1ConvoPart `json:"parts"`
}

type v1Conversation struct {
	SessionID    string         `json:"session_id"`
	Pane         string         `json:"pane"`
	Available    bool           `json:"available"`
	Reason       string         `json:"reason"`
	Agent        string         `json:"agent"`
	Conversation string         `json:"conversation"`
	Target       string         `json:"target"`
	AgentStatus  string         `json:"agent_status"`
	WaitingFor   string         `json:"waiting_for"`
	Title        string         `json:"title"`
	Entries      []v1ConvoEntry `json:"entries"`
}

type app struct {
	stdin        io.Reader
	stdout       io.Writer
	stderr       io.Writer
	httpClient   *http.Client
	getenv       func(string) string
	configPath   string
	jsonOut      bool
	insecureHTTP bool
	urlFlag      string
	tokenFlag    string

	secretsMu sync.Mutex
	secrets   []string
}

type redactWriter struct {
	a *app
	w io.Writer
}

func (rw *redactWriter) Write(p []byte) (int, error) {
	redacted := rw.a.redact(string(p))
	if _, err := io.WriteString(rw.w, redacted); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (a *app) rememberSecret(tok string) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return
	}
	a.secretsMu.Lock()
	defer a.secretsMu.Unlock()
	for _, s := range a.secrets {
		if s == tok {
			return
		}
	}
	a.secrets = append(a.secrets, tok)
}

func (a *app) redact(s string) string {
	a.secretsMu.Lock()
	secrets := make([]string, len(a.secrets))
	copy(secrets, a.secrets)
	a.secretsMu.Unlock()
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	return patTokenRe.ReplaceAllString(s, "[REDACTED]")
}

func scanTokenArgs(args []string) []string {
	var found []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "--token" || arg == "-token" {
			if i+1 < len(args) {
				found = append(found, args[i+1])
				i++
			}
			continue
		}
		if v, ok := strings.CutPrefix(arg, "--token="); ok {
			found = append(found, v)
		} else if v, ok := strings.CutPrefix(arg, "-token="); ok {
			found = append(found, v)
		}
	}
	return found
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, nil))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, httpClient *http.Client) int {
	client := &http.Client{Timeout: 60 * time.Second}
	if httpClient != nil {
		cp := *httpClient
		client = &cp
	}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	a := &app{
		stdin:      stdin,
		stdout:     stdout,
		httpClient: client,
		getenv:     os.Getenv,
	}
	a.stderr = &redactWriter{a: a, w: stderr}
	a.rememberSecret(a.getenv("CORRAL_TOKEN"))
	for _, tok := range scanTokenArgs(args) {
		a.rememberSecret(tok)
	}

	// Parse leading global flags before the subcommand.
	gf := flag.NewFlagSet("corralctl", flag.ContinueOnError)
	gf.SetOutput(a.stderr)
	gf.BoolVar(&a.jsonOut, "json", false, "output raw JSON")
	gf.BoolVar(&a.insecureHTTP, "insecure-http", false, "allow plaintext http:// to non-loopback hosts")
	gf.StringVar(&a.urlFlag, "url", "", "Corral server URL (overrides CORRAL_URL and config)")
	gf.Func("token", "personal access token (overrides CORRAL_TOKEN and config)", func(v string) error {
		a.tokenFlag = v
		a.rememberSecret(v)
		return nil
	})
	gf.StringVar(&a.configPath, "config", "", "config file path (default ~/.config/corral/cli.json)")
	gf.Usage = func() { a.printUsage() }

	if err := gf.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	rest := gf.Args()
	if len(rest) == 0 {
		a.printUsage()
		return exitError
	}

	sub := rest[0]
	subArgs := rest[1:]
	switch sub {
	case "login":
		return a.cmdLogin(subArgs)
	case "hosts":
		return a.cmdHosts(subArgs)
	case "sessions":
		return a.cmdSessions(subArgs)
	case "read":
		return a.cmdRead(subArgs)
	case "send":
		return a.cmdSend(subArgs)
	case "wait":
		return a.cmdWait(subArgs)
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "corralctl %s (%s)\n", version, commit)
		return exitOK
	case "help", "-h", "--help":
		a.printUsage()
		return exitOK
	default:
		fmt.Fprintf(a.stderr, "unknown command: %s\n", sub)
		a.printUsage()
		return exitError
	}
}

func (a *app) printUsage() {
	fmt.Fprint(a.stderr, `Usage:
  corralctl [global flags] <command> [command flags] [args]

Global flags:
  --json            Output raw JSON response
  --url <url>       Corral server URL (env: CORRAL_URL)
  --token <token>   Personal access token (env: CORRAL_TOKEN)
  --config <path>   Config file path (default ~/.config/corral/cli.json)
  --insecure-http   Allow plaintext http:// to non-loopback hosts

Commands:
  login    --url <url> --token <token>
  hosts
  sessions
  read     <session> [--pane <pane>]
  send     <session> --pane <pane> [--expect <target>] <text|->
  wait     <session> --pane <pane> [--timeout 30m] [--interval 2s]
  version
`)
}

func commonBoolFlags() map[string]bool {
	return map[string]bool{
		"json":          true,
		"insecure-http": true,
	}
}

func (a *app) bindCommonFlags(fs *flag.FlagSet) {
	fs.BoolVar(&a.jsonOut, "json", a.jsonOut, "output raw JSON")
	fs.BoolVar(&a.insecureHTTP, "insecure-http", a.insecureHTTP, "allow plaintext http:// to non-loopback hosts")
	fs.StringVar(&a.urlFlag, "url", a.urlFlag, "Corral server URL")
	// Never register any token value as a flag default so help and error outputs cannot leak it.
	fs.Func("token", "personal access token", func(v string) error {
		a.tokenFlag = v
		a.rememberSecret(v)
		return nil
	})
	fs.StringVar(&a.configPath, "config", a.configPath, "config file path")
}

// reorderFlags allows flags to appear after positional arguments (e.g.
// `corralctl read sess1 --pane %1 --json` or `corralctl send sess1 --pane %1 hello`).
func reorderFlags(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			flags = append(flags, arg)
			name := strings.TrimLeft(arg, "-")
			if strings.Contains(name, "=") || boolFlags[name] {
				continue
			}
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, arg)
	}
	return append(flags, pos...)
}

func (a *app) resolveConfigPath() (string, error) {
	if a.configPath != "" {
		return a.configPath, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".config", "corral", "cli.json"), nil
}

func normalizeServerURL(rawURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", err
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("unsupported scheme %q", parsed.Scheme)
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", errors.New("missing host")
	}
	port := parsed.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	p := parsed.EscapedPath()
	if p != "" {
		p = path.Clean(p)
		if p == "." || p == "/" {
			p = ""
		} else {
			p = strings.TrimRight(p, "/")
			if p != "" && !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
		}
	}
	norm := scheme + "://" + net.JoinHostPort(host, port) + p
	if parsed.RawQuery != "" {
		norm += "?" + parsed.RawQuery
	}
	return norm, nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(host)
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func validateServerURL(rawURL string, insecureHTTP bool) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid server URL: %s", rawURL)
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := parsed.Hostname()
	if (scheme != "http" && scheme != "https") || host == "" {
		return fmt.Errorf("invalid server URL: %s", rawURL)
	}
	if scheme == "http" && !insecureHTTP && !isLoopbackHost(host) {
		return fmt.Errorf("refusing plaintext http:// for non-loopback host %q (use https:// or pass --insecure-http)", host)
	}
	return nil
}

func (a *app) loadConfig() (cliConfig, error) {
	overrideURL := strings.TrimSpace(a.urlFlag)
	if overrideURL == "" {
		overrideURL = strings.TrimSpace(a.getenv("CORRAL_URL"))
	}
	overrideToken := strings.TrimSpace(a.tokenFlag)
	if overrideToken == "" {
		overrideToken = strings.TrimSpace(a.getenv("CORRAL_TOKEN"))
	}
	if overrideToken != "" {
		a.rememberSecret(overrideToken)
	}

	var fileCfg cliConfig
	if overrideURL == "" || overrideToken == "" || a.configPath != "" {
		cfgPath, err := a.resolveConfigPath()
		if err == nil {
			if info, serr := os.Stat(cfgPath); serr == nil {
				if perm := info.Mode().Perm(); perm&0o077 != 0 {
					return cliConfig{}, fmt.Errorf("refusing to use config file %s: permissions %04o are too open; run: chmod 600 %s", cfgPath, perm, cfgPath)
				}
				b, rerr := os.ReadFile(cfgPath)
				if rerr != nil {
					return cliConfig{}, fmt.Errorf("reading config file %s: %w", cfgPath, rerr)
				}
				_ = json.Unmarshal(b, &fileCfg)
				a.rememberSecret(fileCfg.Token)
			}
		}
	}

	cfg := fileCfg
	if overrideURL != "" && overrideToken == "" && fileCfg.Token != "" {
		savedURL, serr := normalizeServerURL(fileCfg.URL)
		wantURL, werr := normalizeServerURL(overrideURL)
		if serr != nil || werr != nil || savedURL != wantURL {
			return cliConfig{}, fmt.Errorf("refusing to send saved token for %s to a different server URL %s (pass --token or CORRAL_TOKEN explicitly)", fileCfg.URL, overrideURL)
		}
	}
	if overrideURL != "" {
		cfg.URL = overrideURL
	}
	if overrideToken != "" {
		cfg.Token = overrideToken
	}
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	if cfg.URL == "" || cfg.Token == "" {
		return cfg, errors.New("not configured: run 'corralctl login --url <url> --token <token>' or set CORRAL_URL and CORRAL_TOKEN")
	}
	if err := validateServerURL(cfg.URL, a.insecureHTTP); err != nil {
		return cliConfig{}, err
	}
	return cfg, nil
}

func saveConfigFile(path string, cfg cliConfig) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.CreateTemp(dir, ".cli-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	success := false
	defer func() {
		if !success {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	success = true
	return nil
}

func (a *app) apiDo(ctx context.Context, cfg cliConfig, method, path string, body any) ([]byte, int, error) {
	if err := validateServerURL(cfg.URL, a.insecureHTTP); err != nil {
		return nil, 0, errors.New(a.redact(err.Error()))
	}
	a.rememberSecret(cfg.Token)
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, errors.New(a.redact(err.Error()))
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.URL+path, rdr)
	if err != nil {
		return nil, 0, errors.New(a.redact(err.Error()))
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, 0, err
		}
		return nil, 0, errors.New(a.redact(err.Error()))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		if loc != "" {
			return nil, resp.StatusCode, errors.New(a.redact(fmt.Sprintf("HTTP %d redirect: target address changed to %s (redirects are not followed to protect your token)", resp.StatusCode, loc)))
		}
		return nil, resp.StatusCode, fmt.Errorf("HTTP %d redirect: target address changed (redirects are not followed to protect your token)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, resp.StatusCode, errors.New(a.redact(err.Error()))
	}
	if resp.StatusCode >= 400 {
		var eb apiErrorBody
		if json.Unmarshal(raw, &eb) == nil && (eb.Error != "" || eb.Message != "") {
			return raw, resp.StatusCode, errors.New(a.redact(fmt.Sprintf("HTTP %d (%s): %s", resp.StatusCode, eb.Error, eb.Message)))
		}
		return raw, resp.StatusCode, errors.New(a.redact(fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))))
	}
	return raw, resp.StatusCode, nil
}

func writeRawJSON(w io.Writer, raw []byte) {
	trimmed := bytes.TrimSpace(raw)
	_, _ = w.Write(trimmed)
	_, _ = w.Write([]byte("\n"))
}

// login --------------------------------------------------------------------

func (a *app) cmdLogin(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	a.bindCommonFlags(fs)
	if err := fs.Parse(reorderFlags(args, commonBoolFlags())); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	rawURL := strings.TrimSpace(a.urlFlag)
	if rawURL == "" {
		rawURL = strings.TrimSpace(a.getenv("CORRAL_URL"))
	}
	rawToken := strings.TrimSpace(a.tokenFlag)
	if rawToken == "" {
		rawToken = strings.TrimSpace(a.getenv("CORRAL_TOKEN"))
	}
	a.rememberSecret(rawToken)
	if rawURL == "" || rawToken == "" {
		fmt.Fprintln(a.stderr, "error: --url and --token (or CORRAL_URL and CORRAL_TOKEN) are required")
		return exitError
	}
	if err := validateServerURL(rawURL, a.insecureHTTP); err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	cfg := cliConfig{
		URL:   strings.TrimRight(rawURL, "/"),
		Token: rawToken,
	}
	raw, _, err := a.apiDo(context.Background(), cfg, http.MethodGet, "/api/v1/me", nil)
	if err != nil {
		fmt.Fprintf(a.stderr, "login failed: %v\n", err)
		return exitError
	}
	path, err := a.resolveConfigPath()
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	if err := saveConfigFile(path, cfg); err != nil {
		fmt.Fprintf(a.stderr, "error saving config: %v\n", err)
		return exitError
	}
	if a.jsonOut {
		writeRawJSON(a.stdout, raw)
		return exitOK
	}
	var me v1Me
	_ = json.Unmarshal(raw, &me)
	fmt.Fprintf(a.stdout, "Logged in as %s (%s, scope: %s)\nSaved credentials to %s\n", me.Username, me.Token.Name, me.Token.Scope, path)
	return exitOK
}

// hosts --------------------------------------------------------------------

func (a *app) cmdHosts(args []string) int {
	fs := flag.NewFlagSet("hosts", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	a.bindCommonFlags(fs)
	if err := fs.Parse(reorderFlags(args, commonBoolFlags())); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	cfg, err := a.loadConfig()
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	raw, _, err := a.apiDo(context.Background(), cfg, http.MethodGet, "/api/v1/hosts", nil)
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	if a.jsonOut {
		writeRawJSON(a.stdout, raw)
		return exitOK
	}
	var hosts []v1Host
	if err := json.Unmarshal(raw, &hosts); err != nil {
		fmt.Fprintf(a.stderr, "error parsing response: %v\n", err)
		return exitError
	}
	tw := tabwriter.NewWriter(a.stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tADDRESS\tUSER\tPERSISTENCE")
	for _, h := range hosts {
		addr := h.Address
		if h.Port > 0 && h.Port != 22 {
			addr = fmt.Sprintf("%s:%d", h.Address, h.Port)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", h.ID, h.Name, addr, h.Username, h.Persistence)
	}
	_ = tw.Flush()
	return exitOK
}

// sessions -----------------------------------------------------------------

func (a *app) cmdSessions(args []string) int {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	a.bindCommonFlags(fs)
	if err := fs.Parse(reorderFlags(args, commonBoolFlags())); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	cfg, err := a.loadConfig()
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	raw, _, err := a.apiDo(context.Background(), cfg, http.MethodGet, "/api/v1/sessions", nil)
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	if a.jsonOut {
		writeRawJSON(a.stdout, raw)
		return exitOK
	}
	var sessions []v1Session
	if err := json.Unmarshal(raw, &sessions); err != nil {
		fmt.Fprintf(a.stderr, "error parsing response: %v\n", err)
		return exitError
	}
	tw := tabwriter.NewWriter(a.stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tHOST\tSTATE\tPANE\tAGENT\tSTATUS\tTITLE")
	for _, s := range sessions {
		if len(s.Panes) == 0 {
			title := firstNonEmpty(s.DisplayName, s.MuxSession, s.Title, "-")
			fmt.Fprintf(tw, "%s\t%s\t%s\t-\t-\t-\t%s\n", s.ID, s.HostName, s.State, truncateRunes(title, 48))
			continue
		}
		for _, p := range s.Panes {
			title := firstNonEmpty(p.Label, p.Title, s.DisplayName, s.MuxSession, "-")
			status := p.Status
			if p.WaitKind != "" && status == "blocked" {
				status = status + ":" + p.WaitKind
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				s.ID, s.HostName, s.State, p.PaneID, firstNonEmpty(p.Agent, "-"), firstNonEmpty(status, "-"), truncateRunes(title, 48))
		}
	}
	_ = tw.Flush()
	return exitOK
}

// read ---------------------------------------------------------------------

func (a *app) cmdRead(args []string) int {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	a.bindCommonFlags(fs)
	var pane string
	fs.StringVar(&pane, "pane", "", "pane identifier")
	if err := fs.Parse(reorderFlags(args, commonBoolFlags())); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(a.stderr, "usage: corralctl read <session> [--pane <pane>]")
		return exitError
	}
	sessID := fs.Arg(0)
	cfg, err := a.loadConfig()
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	endpoint := "/api/v1/sessions/" + url.PathEscape(sessID) + "/conversation"
	if pane != "" {
		endpoint += "?pane=" + url.QueryEscape(pane)
	}
	raw, _, err := a.apiDo(context.Background(), cfg, http.MethodGet, endpoint, nil)
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	if a.jsonOut {
		writeRawJSON(a.stdout, raw)
		return exitOK
	}
	var conv v1Conversation
	if err := json.Unmarshal(raw, &conv); err != nil {
		fmt.Fprintf(a.stderr, "error parsing response: %v\n", err)
		return exitError
	}
	if !conv.Available {
		fmt.Fprintf(a.stdout, "Conversation unavailable (%s)\n", firstNonEmpty(conv.Reason, "unknown"))
		return exitOK
	}
	for _, e := range conv.Entries {
		header := fmt.Sprintf("[%s]", e.Role)
		if e.Time != "" {
			header = fmt.Sprintf("[%s %s]", e.Role, e.Time)
		}
		fmt.Fprintln(a.stdout, header)
		for _, p := range e.Parts {
			switch p.Kind {
			case "text":
				if p.Text != "" {
					fmt.Fprintln(a.stdout, p.Text)
				}
			case "thinking":
				if p.Text != "" {
					fmt.Fprintf(a.stdout, "(thinking) %s\n", truncateRunes(strings.ReplaceAll(p.Text, "\n", " "), 120))
				}
			case "tool":
				if p.Tool != nil {
					summary := p.Tool.Name
					if p.Tool.Title != "" {
						summary += ": " + p.Tool.Title
					} else if p.Tool.Detail != "" {
						summary += ": " + truncateRunes(p.Tool.Detail, 80)
					}
					if p.Tool.Error {
						summary += " [error]"
					}
					fmt.Fprintf(a.stdout, "  tool %s\n", summary)
				}
			case "event":
				fmt.Fprintf(a.stdout, "  event: %s %s\n", p.Event, p.Text)
			case "trouble":
				fmt.Fprintf(a.stdout, "  trouble: %s %s\n", p.Trouble, p.Text)
			case "shell":
				if p.Output != "" {
					fmt.Fprintln(a.stdout, p.Output)
				}
				if p.Error != "" {
					fmt.Fprintln(a.stdout, p.Error)
				}
			default:
				if p.Text != "" {
					fmt.Fprintln(a.stdout, p.Text)
				}
			}
		}
	}
	return exitOK
}

// send ---------------------------------------------------------------------

func (a *app) cmdSend(args []string) int {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	a.bindCommonFlags(fs)
	var pane string
	var expect string
	fs.StringVar(&pane, "pane", "", "pane identifier (required)")
	fs.StringVar(&expect, "expect", "", "expected target token from 'read --json' to prevent sending to a changed agent")
	if err := fs.Parse(reorderFlags(args, commonBoolFlags())); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	expectSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "expect" {
			expectSet = true
		}
	})
	if expectSet && strings.TrimSpace(expect) == "" {
		fmt.Fprintln(a.stderr, "error: --expect requires a non-empty target token")
		return exitError
	}
	if fs.NArg() < 2 || pane == "" {
		fmt.Fprintln(a.stderr, "usage: corralctl send <session> --pane <pane> [--expect <target>] <text|->")
		return exitError
	}
	sessID := fs.Arg(0)
	textArg := strings.Join(fs.Args()[1:], " ")
	var text string
	if textArg == "-" {
		b, err := io.ReadAll(io.LimitReader(a.stdin, 1<<20))
		if err != nil {
			fmt.Fprintf(a.stderr, "error reading stdin: %v\n", err)
			return exitError
		}
		text = strings.TrimRight(string(b), "\r\n")
	} else {
		text = textArg
	}
	cfg, err := a.loadConfig()
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	endpoint := "/api/v1/sessions/" + url.PathEscape(sessID) + "/send"
	payload := map[string]string{
		"pane": pane,
		"text": text,
	}
	if expect != "" {
		payload["target"] = expect
	}
	raw, _, err := a.apiDo(context.Background(), cfg, http.MethodPost, endpoint, payload)
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	if a.jsonOut {
		writeRawJSON(a.stdout, raw)
		return exitOK
	}
	fmt.Fprintf(a.stdout, "Sent message to %s (%s)\n", sessID, pane)
	return exitOK
}

// wait ---------------------------------------------------------------------

func (a *app) cmdWait(args []string) int {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	a.bindCommonFlags(fs)
	var pane string
	var timeout time.Duration
	var interval time.Duration
	fs.StringVar(&pane, "pane", "", "pane identifier (required)")
	fs.DurationVar(&timeout, "timeout", 30*time.Minute, "maximum time to wait")
	fs.DurationVar(&interval, "interval", 2*time.Second, "polling interval")
	if err := fs.Parse(reorderFlags(args, commonBoolFlags())); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	if fs.NArg() < 1 || pane == "" {
		fmt.Fprintln(a.stderr, "usage: corralctl wait <session> --pane <pane> [--timeout 30m]")
		return exitError
	}
	if interval <= 0 {
		interval = 2 * time.Second
	}
	sessID := fs.Arg(0)
	cfg, err := a.loadConfig()
	if err != nil {
		fmt.Fprintf(a.stderr, "error: %v\n", err)
		return exitError
	}
	ctx := context.Background()
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	for {
		raw, _, err := a.apiDo(ctx, cfg, http.MethodGet, "/api/v1/sessions", nil)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				fmt.Fprintln(a.stderr, "wait timed out")
				return exitTimeout
			}
			fmt.Fprintf(a.stderr, "error: %v\n", err)
			return exitError
		}
		var sessions []v1Session
		if err := json.Unmarshal(raw, &sessions); err != nil {
			fmt.Fprintf(a.stderr, "error parsing response: %v\n", err)
			return exitError
		}
		foundSess, foundPane := findSessionPane(sessions, sessID, pane)
		if foundSess == nil || foundPane == nil {
			if a.jsonOut {
				out, _ := json.Marshal(map[string]any{
					"session_id": sessID,
					"pane_id":    pane,
					"status":     "exited",
				})
				writeRawJSON(a.stdout, out)
			} else {
				fmt.Fprintf(a.stdout, "%s %s: exited\n", sessID, pane)
			}
			return exitExited
		}
		if foundPane.Status != "working" {
			if a.jsonOut {
				out, _ := json.Marshal(foundPane)
				writeRawJSON(a.stdout, out)
			} else {
				fmt.Fprintf(a.stdout, "%s %s: %s\n", sessID, pane, foundPane.Status)
			}
			return exitCodeForPaneStatus(foundPane.Status)
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			fmt.Fprintln(a.stderr, "wait timed out")
			return exitTimeout
		case <-timer.C:
		}
	}
}

func findSessionPane(sessions []v1Session, sessID, paneID string) (*v1Session, *v1Pane) {
	for i := range sessions {
		if sessions[i].ID != sessID {
			continue
		}
		for j := range sessions[i].Panes {
			if sessions[i].Panes[j].PaneID == paneID {
				return &sessions[i], &sessions[i].Panes[j]
			}
		}
		return &sessions[i], nil
	}
	return nil, nil
}

func exitCodeForPaneStatus(status string) int {
	switch status {
	case "idle", "done":
		return exitOK
	case "blocked":
		return exitBlocked
	case "exited", "ended":
		return exitExited
	default:
		if status == "" {
			return exitOK
		}
		// Unknown non-working status treated as non-zero error.
		return exitError
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func truncateRunes(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-1]) + "…"
}
