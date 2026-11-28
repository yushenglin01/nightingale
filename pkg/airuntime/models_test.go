package airuntime

import (
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"testing"
)

func TestModelsOnlyExposeVisibleConnectionCatalog(t *testing.T) {
	s, err := NewStore(t.TempDir())
	require.NoError(t, err)
	c, err := s.Create(Connection{Name: "fixture", Adapter: "codex_local", Method: "subscription"})
	require.NoError(t, err)
	dir, _ := s.Home(c.ID)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "models_cache.json"), []byte(`{"models":[{"slug":"model-b","display_name":"B","visibility":"list","priority":2,"instructions":"private"},{"slug":"hidden","visibility":"hide","priority":0},{"slug":"model-a","visibility":"list","priority":1},{"slug":"model-a","visibility":"list","priority":3},{"slug":"bad;exec","visibility":"list"}]}`), 0600))
	got, err := s.Models(c.ID)
	require.NoError(t, err)
	require.True(t, got.Supported)
	require.Equal(t, []Model{{ID: "model-a", Name: "model-a"}, {ID: "model-b", Name: "B"}}, got.Models)
	_, err = s.Models("../../other")
	require.Error(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "models_cache.json")))
	got, err = s.Models(c.ID)
	require.NoError(t, err)
	require.Empty(t, got.Models)
}

func TestReasoningCapabilitiesAndValidation(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	c, _ := s.Create(Connection{Name: "fixture", Adapter: "codex_local", Method: "subscription"})
	dir, _ := s.Home(c.ID)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "models_cache.json"), []byte(`{"models":[{"slug":"a","visibility":"list","supported_reasoning_levels":[{"effort":"high"},{"effort":"low"},{"effort":"ultra"},{"effort":"bad"}]},{"slug":"b","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]}]}`), 0600))
	catalog, err := s.Models(c.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"low", "high", "ultra"}, catalog.Models[0].ReasoningEfforts)
	require.Equal(t, []string{"low", "high"}, ModelEfforts(catalog.Models, "default"))
	require.NoError(t, s.ValidateReasoning(c.ID, "a", "ultra"))
	require.Error(t, s.ValidateReasoning(c.ID, "b", "ultra"))
	require.Error(t, s.ValidateReasoning(c.ID, "default", "ultra"))
	require.Error(t, s.ValidateReasoning(c.ID, "unknown", "low"))
	require.NoError(t, s.ValidateReasoning(c.ID, "unknown", ""))
	require.NotEqual(t, ModelTestKey("a", "low"), ModelTestKey("a", "high"))
}
