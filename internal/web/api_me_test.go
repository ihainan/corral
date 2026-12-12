package web

import (
	"net/http"
	"strings"
	"testing"
)

func TestUpdateMeDisplayNameLength(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	cases := []struct {
		name       string
		input      string
		wantStatus int
		wantCode   string
		wantSaved  string
	}{
		{
			name:       "empty_clears_display_name",
			input:      "   ",
			wantStatus: http.StatusOK,
			wantSaved:  "",
		},
		{
			name:       "ascii_64_runes_ok",
			input:      strings.Repeat("a", 64),
			wantStatus: http.StatusOK,
			wantSaved:  strings.Repeat("a", 64),
		},
		{
			name:       "cjk_64_runes_ok",
			input:      strings.Repeat("中", 64),
			wantStatus: http.StatusOK,
			wantSaved:  strings.Repeat("中", 64),
		},
		{
			name:       "padded_64_runes_ok",
			input:      "  " + strings.Repeat("b", 64) + "  ",
			wantStatus: http.StatusOK,
			wantSaved:  strings.Repeat("b", 64),
		},
		{
			name:       "ascii_65_runes_rejected",
			input:      strings.Repeat("a", 65),
			wantStatus: http.StatusBadRequest,
			wantCode:   "display_name_too_long",
		},
		{
			name:       "cjk_65_runes_rejected",
			input:      strings.Repeat("名", 65),
			wantStatus: http.StatusBadRequest,
			wantCode:   "display_name_too_long",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := admin.do("PUT", "/api/me", map[string]any{"display_name": tc.input})
			if r.Status != tc.wantStatus {
				t.Fatalf("PUT /api/me status = %d, want %d (body: %s)", r.Status, tc.wantStatus, r.Body)
			}
			body := r.json()
			if tc.wantCode != "" {
				if got, _ := body["error"].(string); got != tc.wantCode {
					t.Fatalf("error code = %q, want %q (body: %s)", got, tc.wantCode, r.Body)
				}
				return
			}
			if got, _ := body["display_name"].(string); got != tc.wantSaved {
				t.Fatalf("saved display_name = %q, want %q", got, tc.wantSaved)
			}
		})
	}
}
