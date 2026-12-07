package wire

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
)

// paneServer answers pane.read like herdr does for a pane: "recent" is the
// scrollback tail, which a full-screen program on the alternate screen does
// not have (no text, no error); "visible" is the screen.
func paneServer(t *testing.T, recent, visible string) (*Conn, *[]string) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	var mu sync.Mutex
	var asked []string
	go func() {
		sc := bufio.NewScanner(b)
		for sc.Scan() {
			var req struct {
				ID     string         `json:"id"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				return
			}
			src, _ := req.Params["source"].(string)
			mu.Lock()
			asked = append(asked, src)
			mu.Unlock()
			text := visible
			if src == "recent" {
				text = recent
			}
			out, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"read": map[string]any{"text": text}}})
			if _, err := b.Write(append(out, '\n')); err != nil {
				return
			}
		}
	}()
	return NewConn(a), &asked
}

func TestReadPaneRecentBlankFallsBackToVisible(t *testing.T) {
	screen := "Devin\n❭ Ask Devin to build features\n"
	for _, tc := range []struct {
		name, recent, want string
		asked              int
	}{
		{"alternate screen: nothing", "", screen, 2},
		{"alternate screen: blank lines", "\n\n  \n", screen, 2},
		{"alternate screen: only colour resets", "\x1b[0m\n\x1b[39;49m\n", screen, 2},
		{"scrollback", "last line\n", "last line\n", 1},
	} {
		for _, ansi := range []bool{false, true} {
			c, asked := paneServer(t, tc.recent, screen)
			var got string
			var err error
			if ansi {
				got, err = c.ReadPaneANSI(context.Background(), "w1:p1", "recent", 60)
			} else {
				got, err = c.ReadPaneSource(context.Background(), "w1:p1", "recent", 60)
			}
			if err != nil || got != tc.want || len(*asked) != tc.asked {
				t.Fatalf("%s (ansi %v): got %q err %v asked %v", tc.name, ansi, got, err, *asked)
			}
		}
	}
	// Another source is not read twice.
	c, asked := paneServer(t, "", "")
	if got, err := c.ReadPaneSource(context.Background(), "w1:p1", "visible", 0); err != nil || got != "" || len(*asked) != 1 {
		t.Fatalf("visible: %q %v %v", got, err, *asked)
	}
}
