package guardrails

import (
	"strings"
	"testing"
)

func TestRedactTextAndMap(t *testing.T) {
	fakeNsec := "nsec1" + strings.Repeat("a", 58)
	raw := `{"privkey":"deadbeef","macaroon":"abc","msg":"leaked ` + fakeNsec + `","ok":"yes"}`
	got := RedactText(raw)
	for _, leak := range []string{"deadbeef", "abc", fakeNsec} {
		if strings.Contains(got, leak) {
			t.Fatalf("expected %q to be redacted in %s", leak, got)
		}
	}
	if !strings.Contains(got, `"ok":"yes"`) {
		t.Fatalf("non-sensitive field was altered: %s", got)
	}

	m := RedactMap(map[string]any{
		"Authorization": "L402 mac:pre",
		"nested":        map[string]any{"preimage": "00ff", "job_id": "job-1"},
	})
	if m["Authorization"] != "[REDACTED]" {
		t.Fatalf("expected Authorization redacted, got %v", m["Authorization"])
	}
	nested := m["nested"].(map[string]any)
	if nested["preimage"] != "[REDACTED]" || nested["job_id"] != "job-1" {
		t.Fatalf("unexpected nested redaction: %v", nested)
	}
}
