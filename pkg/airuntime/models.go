package airuntime

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

// Model is safe catalog metadata; never return the CLI cache's prompts or credentials.
type Model struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
}
type ModelCatalog struct {
	Supported bool    `json:"supported"`
	Models    []Model `json:"models"`
}

var modelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)

// Models reads the connection's own CLI-discovered catalog. It does not imply
// that a listed model will always be available under the account's quota.
func (s *Store) Models(id string) (ModelCatalog, error) {
	c, err := s.Get(id)
	if err != nil {
		return ModelCatalog{}, err
	}
	result := ModelCatalog{Supported: c.Adapter == "codex_local", Models: []Model{}}
	if !result.Supported {
		return result, nil
	}
	home, err := s.Home(id)
	if err != nil {
		return result, err
	}
	f, err := os.Open(filepath.Join(home, "models_cache.json"))
	if os.IsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer f.Close()
	var cache struct {
		Models []struct {
			Slug       string `json:"slug"`
			Name       string `json:"display_name"`
			Visibility string `json:"visibility"`
			Priority   int    `json:"priority"`
			Efforts    []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err = json.NewDecoder(io.LimitReader(f, 8*1024*1024)).Decode(&cache); err != nil {
		return result, err
	}
	sort.SliceStable(cache.Models, func(i, j int) bool { return cache.Models[i].Priority < cache.Models[j].Priority })
	seen := map[string]bool{}
	for _, m := range cache.Models {
		if m.Visibility != "list" || !modelID.MatchString(m.Slug) || seen[m.Slug] {
			continue
		}
		seen[m.Slug] = true
		name := m.Name
		if name == "" {
			name = m.Slug
		}
		if len(name) > 160 {
			name = m.Slug
		}
		var levels []string
		for _, level := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"} {
			for _, e := range m.Efforts {
				if e.Effort == level {
					levels = append(levels, level)
					break
				}
			}
		}
		result.Models = append(result.Models, Model{ID: m.Slug, Name: name, ReasoningEfforts: levels})
	}
	return result, nil
}

// ModelEfforts only offers levels supported by the selected model. For the CLI
// default alias use the common levels, without guessing which model it resolves to.
func ModelEfforts(models []Model, id string) []string {
	for _, m := range models {
		if m.ID == id {
			return m.ReasoningEfforts
		}
	}
	if id != "default" || len(models) == 0 {
		return nil
	}
	common := append([]string(nil), models[0].ReasoningEfforts...)
	for _, m := range models[1:] {
		filtered := []string{}
		for _, e := range common {
			for _, v := range m.ReasoningEfforts {
				if v == e {
					filtered = append(filtered, e)
					break
				}
			}
		}
		common = filtered
	}
	return common
}
func (s *Store) ValidateReasoning(id, model, effort string) error {
	if effort == "" {
		return nil
	}
	catalog, err := s.Models(id)
	if err != nil {
		return fmt.Errorf("reasoning_catalog_unavailable")
	}
	for _, level := range ModelEfforts(catalog.Models, model) {
		if level == effort {
			return nil
		}
	}
	return fmt.Errorf("reasoning_effort_unsupported: select a supported level for this model")
}
