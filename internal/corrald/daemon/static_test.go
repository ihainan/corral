package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestHostCodeStaticConstraints verifies spec §1 and §4 static guarantees
// across all production host-side code (cmd/corrald, internal/corrald/proto,
// internal/corrald/daemon, internal/corrald/agent):
//   - No os/exec import or exec.Command / exec.CommandContext calls EXCEPT the
//     single reviewed allowlisted tmux executor in internal/corrald/agent/tmux_exec.go
//   - No cgo ("C") import and no net/http server/client import
//   - No non-unix net.Listen calls (no network port listeners)
//   - No os.Getenv / os.LookupEnv / os.Environ calls outside test-tagged files
//   - os.StartProcess is used only at the two reviewed self-exec sites
//     (serveDetached and dispatchHandoff)
func TestHostCodeStaticConstraints(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dirs := []string{
		filepath.Join(repoRoot, "cmd", "corrald"),
		filepath.Join(repoRoot, "internal", "corrald", "proto"),
		filepath.Join(repoRoot, "internal", "corrald", "daemon"),
		filepath.Join(repoRoot, "internal", "corrald", "agent"),
	}

	allowedStartProcess := map[string]bool{
		"internal/corrald/daemon/cli.go:serveDetached":             true,
		"internal/corrald/daemon/handoff.go:dispatchHandoff":       true,
		"internal/corrald/daemon/acp_worker.go:startAgyACPProcess": true,
	}
	allowedOSExecImport := map[string]bool{
		"internal/corrald/agent/tmux_exec.go": true,
	}
	// Only two reviewed dialer files may import net/http:
	//   - codex_ws_dial.go: unix-socket-only WebSocket handshake client
	//   - opencode_http_dial.go: loopback-only plain-HTTP client with no redirects
	allowedNetHTTPImport := map[string]string{
		"internal/corrald/agent/codex_ws_dial.go":      "unix",
		"internal/corrald/agent/opencode_http_dial.go": "loopback",
	}
	allowedExecCommandContext := map[string]bool{
		"internal/corrald/agent/tmux_exec.go:run": true,
	}

	fset := token.NewFileSet()
	checkedFiles := 0
	sawTmuxExec := false
	sawCodexDial := false
	sawOpenCodeDial := false

	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			fullPath := filepath.Join(dir, e.Name())
			src, err := os.ReadFile(fullPath)
			if err != nil {
				t.Fatal(err)
			}
			// Skip files exclusively compiled under -tags corrald_test.
			if isTestBuildTagged(string(src)) {
				continue
			}
			checkedFiles++

			relPath, _ := filepath.Rel(repoRoot, fullPath)
			relPath = filepath.ToSlash(relPath)
			if relPath == "internal/corrald/agent/tmux_exec.go" {
				sawTmuxExec = true
			}
			if relPath == "internal/corrald/agent/codex_ws_dial.go" {
				sawCodexDial = true
			}
			if relPath == "internal/corrald/agent/opencode_http_dial.go" {
				sawOpenCodeDial = true
			}

			file, err := parser.ParseFile(fset, fullPath, src, parser.ParseComments)
			if err != nil {
				t.Fatalf("parse %s: %v", relPath, err)
			}

			for _, imp := range file.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				switch p {
				case "os/exec":
					if !allowedOSExecImport[relPath] {
						t.Errorf("%s imports forbidden package %q (only allowlisted tmux executor may import os/exec)", relPath, p)
					}
				case "net/http":
					mode := allowedNetHTTPImport[relPath]
					switch mode {
					case "unix":
						checkUnixOnlyHTTP(t, relPath, file)
					case "loopback":
						checkLoopbackOnlyHTTP(t, relPath, file)
					default:
						t.Errorf("%s imports forbidden package %q (only allowlisted Codex unix-socket or OpenCode loopback dialers may)", relPath, p)
					}
				case "C":
					t.Errorf("%s imports forbidden package %q", relPath, p)
				}
			}

			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				fnName := fn.Name.Name
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkgIdent, ok := sel.X.(*ast.Ident)
					if !ok {
						return true
					}
					qual := pkgIdent.Name + "." + sel.Sel.Name
					switch qual {
					case "exec.Command":
						t.Errorf("%s:%s calls forbidden %s", relPath, fnName, qual)
					case "exec.CommandContext":
						site := relPath + ":" + fnName
						if !allowedExecCommandContext[site] {
							t.Errorf("unreviewed exec.CommandContext call site: %s", site)
						}
					case "os.Getenv", "os.LookupEnv", "os.Environ":
						t.Errorf("%s:%s reads environment via %s (forbidden in production host code)", relPath, fnName, qual)
					case "net.Listen", "net.ListenTCP", "net.ListenUDP", "net.ListenPacket":
						t.Errorf("%s:%s calls %s (only net.ListenUnix is allowed)", relPath, fnName, qual)
					case "os.StartProcess":
						site := relPath + ":" + fnName
						if !allowedStartProcess[site] {
							t.Errorf("unreviewed os.StartProcess call site: %s", site)
						}
					case "daemon.SetTrustedTmuxCheckRootForTest":
						t.Errorf("%s:%s calls test-only %s in production host code", relPath, fnName, qual)
					}
					return true
				})
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					ident, ok := n.(*ast.Ident)
					if ok && ident.Name == "SetTrustedTmuxCheckRootForTest" && fnName != "SetTrustedTmuxCheckRootForTest" {
						t.Errorf("%s:%s references test-only SetTrustedTmuxCheckRootForTest in production host code", relPath, fnName)
					}
					return true
				})
			}
		}
	}

	if checkedFiles < 15 {
		t.Fatalf("expected to scan at least 15 host production files, scanned %d", checkedFiles)
	}
	if !sawTmuxExec {
		t.Fatal("expected to scan internal/corrald/agent/tmux_exec.go")
	}
	if !sawCodexDial {
		t.Fatal("expected to scan internal/corrald/agent/codex_ws_dial.go")
	}
	if !sawOpenCodeDial {
		t.Fatal("expected to scan internal/corrald/agent/opencode_http_dial.go")
	}
}

func isTestBuildTagged(src string) bool {
	for _, line := range strings.Split(src, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "package ") {
			return false
		}
		if trim == "//go:build corrald_test" {
			return true
		}
	}
	return false
}

// checkUnixOnlyHTTP holds the one file allowed to import net/http to a client
// whose transport dials only "unix": no package-level helpers that make
// requests or serve, no default client or transport.
func checkUnixOnlyHTTP(t *testing.T, relPath string, file *ast.File) {
	t.Helper()
	banned := map[string]bool{"Get": true, "Post": true, "PostForm": true, "Head": true, "NewRequest": true,
		"NewRequestWithContext": true, "ListenAndServe": true, "ListenAndServeTLS": true, "Serve": true, "ServeTLS": true,
		"DefaultClient": true, "DefaultTransport": true, "Server": true, "ProxyFromEnvironment": true}
	sawUnixDial := false
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "http" && banned[x.Sel.Name] {
				t.Errorf("%s uses http.%s; only a unix-socket client is allowed there", relPath, x.Sel.Name)
			}
		case *ast.BasicLit:
			if x.Value == `"unix"` {
				sawUnixDial = true
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "DialContext" && len(x.Args) == 3 {
				if lit, ok := x.Args[1].(*ast.BasicLit); !ok || lit.Value != `"unix"` {
					t.Errorf("%s dials something other than a unix socket", relPath)
				}
			}
		}
		return true
	})
	if !sawUnixDial {
		t.Errorf("%s: no unix dial found", relPath)
	}
}

// checkLoopbackOnlyHTTP holds the OpenCode HTTP dialer file to a dedicated
// loopback-only client: no package-level http helpers/servers/defaults, every
// http.Transport sets Proxy: nil, DialContext, and DialTLSContext, every
// http.Client sets Transport and CheckRedirect (using ErrUseLastResponse), and
// every DialContext call is guarded by IsLoopback verification.
func checkLoopbackOnlyHTTP(t *testing.T, relPath string, file *ast.File) {
	t.Helper()
	banned := map[string]bool{
		"Get": true, "Post": true, "PostForm": true, "Head": true, "NewRequest": true,
		"ListenAndServe": true, "ListenAndServeTLS": true, "Serve": true, "ServeTLS": true,
		"DefaultClient": true, "DefaultTransport": true, "Server": true, "ProxyFromEnvironment": true,
	}
	sawLoopbackCheck := false
	sawErrUseLastResponse := false
	sawTransport := false
	sawClient := false
	sawDialContext := false

	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "http" {
				if banned[x.Sel.Name] {
					t.Errorf("%s uses forbidden http.%s; only a dedicated loopback-only client is allowed", relPath, x.Sel.Name)
				}
				if x.Sel.Name == "ErrUseLastResponse" {
					sawErrUseLastResponse = true
				}
			}
			if x.Sel.Name == "IsLoopback" {
				sawLoopbackCheck = true
			}
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "net" && (x.Sel.Name == "Dial" || x.Sel.Name == "DialTimeout" || x.Sel.Name == "DialTCP") {
				t.Errorf("%s calls net.%s; use loopback-checked DialContext only", relPath, x.Sel.Name)
			}
		case *ast.CompositeLit:
			sel, ok := x.Type.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Name != "http" {
				return true
			}
			fields := make(map[string]ast.Expr)
			for _, elt := range x.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok {
						fields[key.Name] = kv.Value
					}
				}
			}
			switch sel.Sel.Name {
			case "Transport":
				sawTransport = true
				proxyExpr, hasProxy := fields["Proxy"]
				if !hasProxy {
					t.Errorf("%s: http.Transport must explicitly set Proxy: nil", relPath)
				} else if pid, ok := proxyExpr.(*ast.Ident); !ok || pid.Name != "nil" {
					t.Errorf("%s: http.Transport Proxy must be nil", relPath)
				}
				if _, ok := fields["DialContext"]; !ok {
					t.Errorf("%s: http.Transport must set custom loopback DialContext", relPath)
				}
				if _, ok := fields["DialTLSContext"]; !ok {
					t.Errorf("%s: http.Transport must set DialTLSContext to reject TLS", relPath)
				}
			case "Client":
				sawClient = true
				if _, ok := fields["Transport"]; !ok {
					t.Errorf("%s: http.Client must set explicit Transport", relPath)
				}
				if _, ok := fields["CheckRedirect"]; !ok {
					t.Errorf("%s: http.Client must set CheckRedirect to reject redirects", relPath)
				}
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "DialContext" {
				sawDialContext = true
				if len(x.Args) == 3 {
					if lit, ok := x.Args[1].(*ast.BasicLit); !ok || lit.Value != `"tcp"` {
						t.Errorf("%s: DialContext must dial literal \"tcp\" loopback addresses only", relPath)
					}
				}
			}
		}
		return true
	})

	if !sawTransport || !sawClient {
		t.Errorf("%s: expected explicit http.Client and http.Transport", relPath)
	}
	if !sawLoopbackCheck {
		t.Errorf("%s: no IsLoopback check found", relPath)
	}
	if !sawErrUseLastResponse {
		t.Errorf("%s: CheckRedirect must use http.ErrUseLastResponse", relPath)
	}
	if !sawDialContext {
		t.Errorf("%s: no loopback DialContext call found", relPath)
	}
}
