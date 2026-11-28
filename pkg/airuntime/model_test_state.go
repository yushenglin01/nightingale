package airuntime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// ModelTest is historical verification, not a guarantee of future availability.
// No prompts, credentials or provider error details are retained.
type ModelTest struct {
	Success    bool  `json:"success"`
	TestedAt   int64 `json:"tested_at"`
	StartedAt  int64 `json:"started_at"`
	DurationMs int64 `json:"duration_ms"`
}

func (s *Store) modelTests(id string) map[string]ModelTest {
	dir, err := s.Home(id)
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "model-tests.json"))
	if err != nil {
		return nil
	}
	var tests map[string]ModelTest
	_ = json.Unmarshal(b, &tests)
	return tests
}
func (s *Store) RecordModelTest(id, model string, started time.Time, success bool, duration int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.Get(id); err != nil {
		return nil
	} // deleted during probe
	dir, _ := s.Home(id)
	reset, _ := os.ReadFile(filepath.Join(dir, "test-reset"))
	epoch, _ := strconv.ParseInt(string(reset), 10, 64)
	if started.UnixNano() < epoch {
		return nil
	} // credentials changed during probe
	tests := s.modelTests(id)
	if tests == nil {
		tests = map[string]ModelTest{}
	}
	if tests[model].StartedAt > started.UnixNano() {
		return nil
	}
	tests[model] = ModelTest{success, time.Now().Unix(), started.UnixNano(), duration}
	b, err := json.Marshal(tests)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "model-tests.tmp")
	if err = os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "model-tests.json"))
}

func ModelTestKey(model, effort string) string {
	if effort == "" {
		return model
	}
	return model + "#reasoning=" + effort
}
