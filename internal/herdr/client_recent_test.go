package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"

	"github.com/ihainan/corral/internal/herdr/wire"
)

// oneShotHerdr answers like herdr 0.8: one request per connection, then it
// closes it; "recent" is the scrollback tail (blank for a full-screen program
// on the alternate screen), "visible" the screen.
type oneShotHerdr struct {
	mu            sync.Mutex
	recent, shown string
	asked         []string
}

func (h *oneShotHerdr) conn(t *testing.T) *wire.Conn {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	go func() {
		defer b.Close()
		line, err := bufio.NewReader(b).ReadBytes('\n')
		if err != nil {
			return
		}
		var req struct {
			ID     string         `json:"id"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(line, &req) != nil {
			return
		}
		src, _ := req.Params["source"].(string)
		_, ansi := req.Params["format"]
		h.mu.Lock()
		h.asked = append(h.asked, src+map[bool]string{true: "+ansi", false: ""}[ansi])
		text := h.shown
		if src == "recent" {
			text = h.recent
		}
		h.mu.Unlock()
		out, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"read": map[string]any{"text": text}}})
		_, _ = b.Write(append(out, '\n'))
	}()
	return wire.NewConn(a)
}

func (h *oneShotHerdr) client(t *testing.T) *Client {
	return &Client{w: h.conn(t), redial: func(context.Context) (*Client, error) { return &Client{w: h.conn(t)}, nil }}
}

func TestClientRecentBlankReadsVisibleOnANewConnection(t *testing.T) {
	screen := "❭ Ask Devin to build features\n"
	for _, tc := range []struct {
		name, recent, want string
		asked              int
	}{
		{"alternate screen: nothing", "", screen, 2},
		{"alternate screen: blank lines", "\n \n", screen, 2},
		{"alternate screen: colour resets only", "\x1b[0m\n", screen, 2},
		{"scrollback", "tail\n", "tail\n", 1},
	} {
		for _, ansi := range []bool{false, true} {
			h := &oneShotHerdr{recent: tc.recent, shown: screen}
			c := h.client(t)
			var got string
			var err error
			if ansi {
				got, err = c.ReadPaneANSI(context.Background(), "w1:p1", "recent", 60)
			} else {
				got, err = c.ReadPaneSource(context.Background(), "w1:p1", "recent", 60)
			}
			if err != nil || got != tc.want || len(h.asked) != tc.asked {
				t.Fatalf("%s (ansi %v): %q %v asked %v", tc.name, ansi, got, err, h.asked)
			}
			if ansi && tc.asked == 2 && h.asked[1] != "visible+ansi" {
				t.Fatalf("%s: second read lost ANSI: %v", tc.name, h.asked)
			}
		}
	}
	// A client that cannot dial again says so rather than answering blank.
	h := &oneShotHerdr{shown: screen}
	if _, err := (&Client{w: h.conn(t)}).ReadPaneSource(context.Background(), "w1:p1", "recent", 60); err == nil {
		t.Fatal("blank recent with no redial: want an error")
	}
	if !wire.RecentBlank("recent", "\x1b[0m\n") || wire.RecentBlank("visible", "") || wire.RecentBlank("recent", "x") {
		t.Fatal("RecentBlank")
	}
}
