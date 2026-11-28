package llm

import "testing"

func TestReasoningChangesClientFingerprint(t *testing.T) {
	cache := &ClientCache{}
	a := &Config{Provider: "agent_runtime", Model: "a", ReasoningEffort: "low"}
	before := cache.fingerprint(a)
	a.ReasoningEffort = "high"
	if before == cache.fingerprint(a) {
		t.Fatal("reasoning settings reused the wrong client")
	}
}
