package airuntime

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestModelVerificationPersistenceAndInvalidation(t *testing.T) {
	root := t.TempDir()
	s, _ := NewStore(root)
	c, err := s.Create(Connection{Name: "test", Adapter: "codex_local", Method: "subscription"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := s.RecordModelTest(c.ID, "default", start, true, 42); err != nil {
		t.Fatal(err)
	}
	reopened, _ := NewStore(root)
	items, _ := reopened.List()
	if !items[0].Tests["default"].Success || items[0].Tests["other"].TestedAt != 0 {
		t.Fatal("model-specific result did not persist")
	}
	later := start.Add(time.Second)
	_ = s.RecordModelTest(c.ID, "default", later, false, 50)
	_ = s.RecordModelTest(c.ID, "default", start, true, 42)
	if s.modelTests(c.ID)["default"].Success {
		t.Fatal("stale success replaced newer failure")
	}
	dir, _ := s.Home(c.ID)
	_ = os.WriteFile(filepath.Join(dir, "test-reset"), []byte(fmt.Sprint(later.Add(time.Second).UnixNano())), 0600)
	_ = os.Remove(filepath.Join(dir, "model-tests.json"))
	_ = s.RecordModelTest(c.ID, "default", later, true, 42)
	if len(s.modelTests(c.ID)) != 0 {
		t.Fatal("old credentials test survived reauthorization")
	}
	_ = s.Delete(c.ID)
	_ = s.RecordModelTest(c.ID, "default", time.Now(), true, 42)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("deleted credentials directory recreated")
	}
}
