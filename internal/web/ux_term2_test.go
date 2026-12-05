package web

import (
	"context"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestRecordingSessionNameSelectionAndStore(t *testing.T) {
	cases := []struct {
		name string
		info term.Info
		want string
	}{
		{
			name: "display name takes precedence",
			info: term.Info{DisplayName: "Prod Deploy", MuxSession: "corral-admin", Title: "bash", Persistence: "tmux"},
			want: "Prod Deploy",
		},
		{
			name: "tmux mux session used when no display name",
			info: term.Info{MuxSession: "corral-admin", Title: "alice@box:~", Persistence: "tmux"},
			want: "corral-admin",
		},
		{
			name: "terminal title used for plain shell",
			info: term.Info{Title: "vim notes.md", Persistence: "none"},
			want: "vim notes.md",
		},
		{
			name: "persistence fallback for unnamed herdr",
			info: term.Info{Persistence: "herdr"},
			want: "herdr",
		},
		{
			name: "long title truncated cleanly to 120 runes",
			info: term.Info{Title: strings.Repeat("中", 140), Persistence: "none"},
			want: strings.Repeat("中", 120),
		},
		{
			name: "empty for plain shell without title",
			info: term.Info{Persistence: "none"},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := recordingSessionName(tc.info); got != tc.want {
				t.Fatalf("recordingSessionName() = %q, want %q", got, tc.want)
			}
		})
	}

	h := newHarness(t)
	admin := h.admin()
	ctx := context.Background()
	rec := &store.Recording{
		ID:          "aabbccddeeff0011",
		OwnerID:     1,
		OwnerName:   "admin",
		HostID:      1,
		HostName:    "tmux-box",
		SessionName: "corral-admin",
		StartedAt:   1700000000,
	}
	if err := h.store.CreateRecording(ctx, rec); err != nil {
		t.Fatalf("CreateRecording: %v", err)
	}
	got, err := h.store.RecordingByID(ctx, rec.ID)
	if err != nil {
		t.Fatalf("RecordingByID: %v", err)
	}
	if got.SessionName != "corral-admin" {
		t.Fatalf("SessionName = %q, want %q", got.SessionName, "corral-admin")
	}
	if err := h.store.UpdateRecordingSessionName(ctx, rec.ID, "renamed-sess"); err != nil {
		t.Fatalf("UpdateRecordingSessionName: %v", err)
	}
	r := admin.do("GET", "/api/recordings", nil)
	mustStatus(t, r, 200, "list recordings")
	items, _ := r.json()["recordings"].([]any)
	if len(items) != 1 {
		t.Fatalf("recordings len = %d, want 1", len(items))
	}
	first := items[0].(map[string]any)
	if first["session_name"] != "renamed-sess" {
		t.Fatalf("API session_name = %v, want renamed-sess", first["session_name"])
	}
}

func TestDeviceScopedFontSizeAndKeybarSettings(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	me := admin.do("GET", "/api/me", nil)
	mustStatus(t, me, 200, "me")
	uid := me.json()["id"].(float64)

	cases := []struct {
		name   string
		set    map[string]any
		status int
	}{
		{"desktop font and keybar", map[string]any{"fontSize": 20, "keybar": false}, 200},
		{"phone font and keybar", map[string]any{"fontSizePhone": 12, "keybarPhone": true}, 200},
		{"tablet font and keybar", map[string]any{"fontSizeTablet": 16, "keybarTablet": false}, 200},
		{"phone font out of range", map[string]any{"fontSizePhone": 99}, 400},
		{"tablet font out of range", map[string]any{"fontSizeTablet": 5}, 400},
		{"phone keybar wrong type", map[string]any{"keybarPhone": "yes"}, 400},
		{"tablet keybar wrong type", map[string]any{"keybarTablet": 1}, 400},
	}
	seq := 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seq++
			r := admin.do("PATCH", "/api/me/settings", map[string]any{
				"user":   uid,
				"writer": "devscope1",
				"seq":    seq,
				"set":    tc.set,
			})
			mustStatus(t, r, tc.status, tc.name)
		})
	}

	got := admin.do("GET", "/api/me/settings", nil)
	mustStatus(t, got, 200, "get settings")
	m := got.json()
	if m["fontSize"] != float64(20) || m["fontSizePhone"] != float64(12) || m["fontSizeTablet"] != float64(16) {
		t.Fatalf("unexpected device font sizes: %v", m)
	}
	if m["keybar"] != false || m["keybarPhone"] != true || m["keybarTablet"] != false {
		t.Fatalf("unexpected device keybar values: %v", m)
	}
}

func TestBootRecordingDays(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	// Recording disabled by default: recording_days omitted.
	r1 := admin.do("GET", "/api/bootstrap", nil)
	mustStatus(t, r1, 200, "boot off")
	if _, ok := r1.json()["recording_days"]; ok {
		t.Fatalf("recording_days should be omitted when recording is off, got %v", r1.json()["recording_days"])
	}

	// Enable recording with 45 retention days -> boot reports recording_days=45.
	put := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingRecording:     true,
			SettingRecordingDays: 45,
		},
	})
	mustStatus(t, put, 200, "enable recording")

	r2 := admin.do("GET", "/api/bootstrap", nil)
	mustStatus(t, r2, 200, "boot on")
	if r2.json()["recording_days"] != float64(45) {
		t.Fatalf("recording_days = %v, want 45", r2.json()["recording_days"])
	}
}
