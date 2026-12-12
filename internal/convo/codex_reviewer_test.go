package convo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexApprovalsReviewer(t *testing.T) {
	t.Run("turn_context auto_review", func(t *testing.T) {
		c := NewCodex()
		c.Feed([]byte(strings.Join([]string{
			codexLine(t, "session_meta", map[string]any{"id": "s-auto"}),
			codexLine(t, "turn_context", map[string]any{
				"model":              "gpt-6.1-sol",
				"approval_policy":    "on-request",
				"approvals_reviewer": "auto_review",
			}),
			codexLine(t, "event_msg", map[string]any{"type": "task_complete"}),
		}, "")))
		m := c.Meta()
		if m.Mode != "on-request" {
			t.Fatalf("Mode = %q, want on-request", m.Mode)
		}
		if m.ApprovalsReviewer != "auto_review" {
			t.Fatalf("ApprovalsReviewer = %q, want auto_review", m.ApprovalsReviewer)
		}
	})

	t.Run("thread_settings_applied auto_review and switch to user", func(t *testing.T) {
		c := NewCodex()
		c.Feed([]byte(strings.Join([]string{
			codexLine(t, "event_msg", map[string]any{
				"type": "thread_settings_applied",
				"thread_settings": map[string]any{
					"model":              "gpt-6.1-sol",
					"approval_policy":    "on-request",
					"approvals_reviewer": "auto_review",
				},
			}),
		}, "")))
		if got := c.Meta().ApprovalsReviewer; got != "auto_review" {
			t.Fatalf("after auto_review settings: ApprovalsReviewer = %q, want auto_review", got)
		}

		// Subsequent turn_context without approvals_reviewer keeps the last known value.
		c.Feed([]byte(codexLine(t, "turn_context", map[string]any{
			"model":           "gpt-6.1-sol",
			"approval_policy": "on-request",
		})))
		if got := c.Meta().ApprovalsReviewer; got != "auto_review" {
			t.Fatalf("after omitted field: ApprovalsReviewer = %q, want auto_review", got)
		}

		// Switching back to user overwrites auto_review.
		c.Feed([]byte(codexLine(t, "event_msg", map[string]any{
			"type": "thread_settings_applied",
			"thread_settings": map[string]any{
				"approval_policy":    "on-request",
				"approvals_reviewer": "user",
			},
		})))
		if got := c.Meta().ApprovalsReviewer; got != "user" {
			t.Fatalf("after user settings: ApprovalsReviewer = %q, want user", got)
		}
	})

	t.Run("user reviewer from neutral rollout and fixture", func(t *testing.T) {
		c := NewCodex()
		c.Feed([]byte(codexLine(t, "turn_context", map[string]any{
			"model":              "gpt-6.1-sol",
			"approval_policy":    "on-request",
			"approvals_reviewer": "user",
		})))
		if got := c.Meta().ApprovalsReviewer; got != "user" {
			t.Fatalf("ApprovalsReviewer = %q, want user", got)
		}

		raw, err := os.ReadFile(filepath.Join("testdata", "codex-rollouts", "function-mode.jsonl"))
		if err != nil {
			t.Fatalf("read fixture: %v", err)
		}
		cf := NewCodex()
		cf.Feed(raw)
		if got := cf.Meta().ApprovalsReviewer; got != "user" {
			t.Fatalf("fixture ApprovalsReviewer = %q, want user", got)
		}
	})

	t.Run("missing approvals_reviewer stays empty", func(t *testing.T) {
		c := NewCodex()
		c.Feed([]byte(strings.Join([]string{
			codexLine(t, "turn_context", map[string]any{
				"model":           "gpt-6.1-sol",
				"approval_policy": "on-request",
			}),
			codexLine(t, "event_msg", map[string]any{
				"type": "thread_settings_applied",
				"thread_settings": map[string]any{
					"model":           "gpt-6.1-sol",
					"approval_policy": "on-request",
				},
			}),
		}, "")))
		m := c.Meta()
		if m.Mode != "on-request" {
			t.Fatalf("Mode = %q, want on-request", m.Mode)
		}
		if m.ApprovalsReviewer != "" {
			t.Fatalf("ApprovalsReviewer = %q, want empty", m.ApprovalsReviewer)
		}
	})

	t.Run("prepend inherits older reviewer only when newer omitted it", func(t *testing.T) {
		older := NewCodex()
		older.Feed([]byte(codexLine(t, "turn_context", map[string]any{
			"approval_policy":    "on-request",
			"approvals_reviewer": "auto_review",
		})))
		newer := NewCodex()
		newer.Feed([]byte(codexLine(t, "event_msg", map[string]any{"type": "task_complete"})))
		newer.Prepend(older)
		if got := newer.Meta().ApprovalsReviewer; got != "auto_review" {
			t.Fatalf("prepend inherit: ApprovalsReviewer = %q, want auto_review", got)
		}

		older2 := NewCodex()
		older2.Feed([]byte(codexLine(t, "turn_context", map[string]any{
			"approval_policy":    "on-request",
			"approvals_reviewer": "auto_review",
		})))
		newer2 := NewCodex()
		newer2.Feed([]byte(codexLine(t, "turn_context", map[string]any{
			"approval_policy":    "on-request",
			"approvals_reviewer": "user",
		})))
		newer2.Prepend(older2)
		if got := newer2.Meta().ApprovalsReviewer; got != "user" {
			t.Fatalf("prepend newer wins: ApprovalsReviewer = %q, want user", got)
		}
	})
}
