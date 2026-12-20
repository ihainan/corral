package wire

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"reflect"
	"testing"
	"time"
)

func TestSendInputOmitsNilKeysAndEmptyText(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		keys     []string
		wantText bool
		wantKeys bool
	}{
		{
			name:     "nil_keys_omitted",
			text:     "hello",
			keys:     nil,
			wantText: true,
			wantKeys: false,
		},
		{
			name:     "empty_keys_omitted",
			text:     "hello",
			keys:     []string{},
			wantText: true,
			wantKeys: false,
		},
		{
			name:     "empty_text_omitted",
			text:     "",
			keys:     []string{"enter"},
			wantText: false,
			wantKeys: true,
		},
		{
			name:     "both_text_and_keys_present",
			text:     "hello",
			keys:     []string{"enter"},
			wantText: true,
			wantKeys: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			defer clientConn.Close()
			defer serverConn.Close()

			type capturedReq struct {
				Method string
				Params map[string]json.RawMessage
				Err    error
			}
			gotCh := make(chan capturedReq, 1)
			go func() {
				defer serverConn.Close()
				line, err := bufio.NewReader(serverConn).ReadBytes('\n')
				if err != nil {
					gotCh <- capturedReq{Err: err}
					return
				}
				var req struct {
					ID     string                     `json:"id"`
					Method string                     `json:"method"`
					Params map[string]json.RawMessage `json:"params"`
				}
				if err := json.Unmarshal(line, &req); err != nil {
					gotCh <- capturedReq{Err: err}
					return
				}
				gotCh <- capturedReq{Method: req.Method, Params: req.Params}
				_, _ = serverConn.Write([]byte(`{"id":"` + req.ID + `","result":{"type":"ok"}}` + "\n"))
			}()

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			c := NewConn(clientConn)
			if err := c.SendInput(ctx, "p1", tc.text, tc.keys); err != nil {
				t.Fatalf("SendInput returned error: %v", err)
			}

			got := <-gotCh
			if got.Err != nil {
				t.Fatalf("server read/unmarshal failed: %v", got.Err)
			}
			if got.Method != "pane.send_input" {
				t.Fatalf("method = %q, want pane.send_input", got.Method)
			}

			var paneID string
			if err := json.Unmarshal(got.Params["pane_id"], &paneID); err != nil || paneID != "p1" {
				t.Fatalf("pane_id = %s (err=%v), want \"p1\"", string(got.Params["pane_id"]), err)
			}

			rawText, hasText := got.Params["text"]
			if hasText != tc.wantText {
				t.Fatalf("hasText = %v (raw=%s), want %v", hasText, string(rawText), tc.wantText)
			}
			if tc.wantText {
				var text string
				if err := json.Unmarshal(rawText, &text); err != nil || text != tc.text {
					t.Fatalf("text = %q (err=%v), want %q", text, err, tc.text)
				}
			}

			rawKeys, hasKeys := got.Params["keys"]
			if hasKeys != tc.wantKeys {
				t.Fatalf("hasKeys = %v (raw=%s), want %v", hasKeys, string(rawKeys), tc.wantKeys)
			}
			if tc.wantKeys {
				var keys []string
				if err := json.Unmarshal(rawKeys, &keys); err != nil || !reflect.DeepEqual(keys, tc.keys) {
					t.Fatalf("keys = %v (err=%v), want %v", keys, err, tc.keys)
				}
			}
		})
	}
}
