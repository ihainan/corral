package web

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestIsWheelInput(t *testing.T) {
	yes := [][]byte{
		[]byte("\x1b[<64;10;20M"),
		[]byte("\x1b[<65;1;1m"),
		[]byte("\x1b[<66;5;5M"),
		[]byte("\x1b[<80;5;5M"), // wheel with modifier bits
		{0x1b, '[', 'M', 32 + 64, 33, 33},
		{0x1b, '[', 'M', 32 + 65, 40, 40},
	}
	for _, b := range yes {
		if !isWheelInput(b) {
			t.Errorf("isWheelInput(%q) = false, want true", b)
		}
	}
	no := [][]byte{
		nil,
		[]byte(""),
		[]byte("a"),
		[]byte("\r"),
		[]byte("\x03"),
		[]byte("\x1b[<0;10;20M"), // left click, not wheel
		[]byte("\x1b[<2;10;20M"), // right click
		{0x1b, '[', 'M', 32 + 0, 33, 33},
	}
	for _, b := range no {
		if isWheelInput(b) {
			t.Errorf("isWheelInput(%q) = true, want false", b)
		}
	}
}

func TestViewerSizePolicyAndHandoverWS(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv := h.sshServer(t.TempDir())
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": h.hostFor(admin, srv.Addr.Port)})
	mustStatus(t, r, 201, "open")
	id := r.json()["id"].(string)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	type note struct {
		T          string
		Cols, Rows int
		Own        bool
		Ack        int64
	}
	nextSize := func(ws *websocket.Conn) note {
		t.Helper()
		for {
			typ, b, err := ws.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var n note
			if typ == websocket.MessageText && json.Unmarshal(b, &n) == nil && n.T == "size" {
				return n
			}
		}
	}
	send := func(ws *websocket.Conn, v map[string]any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Desktop opens first with take=false -> becomes controller because nobody is in charge.
	desk, err := h.dialWS(admin, id, "?viewer=desktop001")
	if err != nil {
		t.Fatal(err)
	}
	defer desk.CloseNow()
	nextSize(desk) // attach note
	send(desk, map[string]any{"t": "resize", "cols": 111, "rows": 28, "seq": 1, "take": false})
	if n := nextSize(desk); n.Cols != 111 || n.Rows != 28 || !n.Own || n.Ack != 1 {
		t.Fatalf("desktop initial control: %+v", n)
	}

	// 2. Phone opens without input (take=false) -> does NOT steal desktop's size.
	phone, err := h.dialWS(admin, id, "?viewer=phone00001")
	if err != nil {
		t.Fatal(err)
	}
	nextSize(phone) // attach note
	send(phone, map[string]any{"t": "resize", "cols": 30, "rows": 27, "seq": 1, "take": false})
	if n := nextSize(phone); n.Cols != 111 || n.Rows != 28 || n.Own || n.Ack != 1 {
		t.Fatalf("phone open without input: %+v", n)
	}

	// 3. Phone acts (take=true) -> takes over size; desktop follows.
	send(phone, map[string]any{"t": "resize", "cols": 30, "rows": 27, "seq": 2, "take": true})
	if n := nextSize(phone); n.Cols != 30 || n.Rows != 27 || !n.Own || n.Ack != 2 {
		t.Fatalf("phone after takeover: %+v", n)
	}
	if n := nextSize(desk); n.Cols != 30 || n.Rows != 27 || n.Own {
		t.Fatalf("desktop after phone takeover: %+v", n)
	}

	// 4. Phone closes -> desktop immediately recovers 111x28 and Own=true without any key press.
	_ = phone.Close(websocket.StatusNormalClosure, "bye")
	if n := nextSize(desk); n.Cols != 111 || n.Rows != 28 || !n.Own {
		t.Fatalf("desktop after phone closed: %+v", n)
	}

	// 5. Legacy client omitting take does not steal control; legacy client with take=true still takes over.
	legacy, err := h.dialWS(admin, id, "?viewer=legacy0001")
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.CloseNow()
	nextSize(legacy)
	send(legacy, map[string]any{"t": "resize", "cols": 75, "rows": 20, "seq": 1})
	if n := nextSize(legacy); n.Cols != 111 || n.Rows != 28 || n.Own || n.Ack != 1 {
		t.Fatalf("legacy without take: %+v", n)
	}
	send(legacy, map[string]any{"t": "resize", "cols": 75, "rows": 20, "seq": 2, "take": true})
	if n := nextSize(legacy); n.Cols != 75 || n.Rows != 20 || !n.Own || n.Ack != 2 {
		t.Fatalf("legacy with take=true: %+v", n)
	}
	if n := nextSize(desk); n.Cols != 75 || n.Rows != 20 || n.Own {
		t.Fatalf("desktop after legacy takeover: %+v", n)
	}
}
