package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every refusal of a message or a key to an agent (convoPress) has words
// for the person in both languages: an "error.<code>" of the page's, or a
// case of the chat page's own. Without, the gateway's English sentence was
// what the chat page showed ("it waits for an answer, or …", a herdr pane's
// Claude Code with /usage open, 10-31).
func TestConvoPressRefusalsWorded(t *testing.T) {
	src, err := os.ReadFile("conversation.go")
	if err != nil {
		t.Fatal(err)
	}
	// (convoPress reads the request and hands it to convoPressWithBody,
	// which the token API's send shares: the refusals are in both.)
	var body string
	for _, fn := range []string{"func (s *Server) convoPress(", "func (s *Server) convoPressWithBody(", "func (s *Server) convoPressAttempt("} {
		part := string(src)
		i := strings.Index(part, fn)
		if i < 0 {
			t.Fatalf("%s not found", fn)
		}
		part = part[i:]
		if j := strings.Index(part[1:], "\nfunc "); j >= 0 {
			part = part[:j+1]
		}
		body += part
	}
	words, err := os.ReadFile("../../web/src/i18n.ts")
	if err != nil {
		t.Fatal(err)
	}
	// (The page words a refusal in the shared send path, which the composer,
	// review comments and broadcast use; AgentsChat keeps the rest.)
	var chat []byte
	for _, f := range []string{"../../web/src/pages/AgentsChat.tsx", "../../web/src/terminal/conversationSend.ts"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		chat = append(chat, b...)
	}
	// (The Chinese block first, the English after it: each its own.)
	locales := strings.SplitN(string(words), "\n}\n", 3)
	if len(locales) < 2 {
		t.Fatal("i18n.ts: two locales not found")
	}
	codes := map[string]bool{}
	for _, m := range regexp.MustCompile(`writeError\(w, http\.Status\w+, "([a-z_]+)"`).FindAllStringSubmatch(body, -1) {
		codes[m[1]] = true
	}
	if len(codes) < 5 {
		t.Fatalf("only %d codes found in convoPress: the pattern no longer matches", len(codes))
	}
	for code := range codes {
		// (A case of the page's own counts only when it holds for every
		// one: "e.code === 'x')" or "e.code === 'x' ||", not "… && something".)
		if regexp.MustCompile(`e\.code === '` + code + `'(\)| \|\|)`).Match(chat) {
			continue
		}
		for n, l := range locales[:2] {
			if !strings.Contains(l, "'error."+code+"':") {
				t.Errorf("%q: no words for it in locale %d (an 'error.%s' key, or a case in the page's refusal wording)", code, n, code)
			}
		}
	}
}
