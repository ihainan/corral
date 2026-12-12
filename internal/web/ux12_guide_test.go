package web

import "testing"

// TestUX12GuideOnboardingDismissedPref verifies that onboardingDismissed is
// stored in existing user preferences without adding a new DB table, accepts
// booleans, persists across GET /api/me/settings, and rejects non-booleans.
func TestUX12GuideOnboardingDismissedPref(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := admin.do("GET", "/api/me", nil).json()["id"]
	patch := func(seq int, set map[string]any) resp {
		return admin.do("PATCH", "/api/me/settings", map[string]any{
			"user":   uid,
			"writer": "onboarding-test",
			"seq":    seq,
			"set":    set,
		})
	}

	cases := []struct {
		name       string
		val        any
		wantStatus int
		wantSaved  any
	}{
		{name: "dismiss true", val: true, wantStatus: 200, wantSaved: true},
		{name: "reopen false", val: false, wantStatus: 200, wantSaved: false},
		{name: "reject string", val: "true", wantStatus: 400},
		{name: "reject number", val: 1, wantStatus: 400},
		{name: "reject null", val: nil, wantStatus: 400},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := patch(i+1, map[string]any{"onboardingDismissed": tc.val})
			mustStatus(t, r, tc.wantStatus, tc.name)
			if tc.wantStatus == 200 {
				got := admin.do("GET", "/api/me/settings", nil).json()
				if got["onboardingDismissed"] != tc.wantSaved {
					t.Fatalf("onboardingDismissed = %v, want %v", got["onboardingDismissed"], tc.wantSaved)
				}
			}
		})
	}
}
