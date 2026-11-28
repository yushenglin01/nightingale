package router

import (
	"fmt"
	"github.com/ccfos/nightingale/v6/models"
	"github.com/ccfos/nightingale/v6/pkg/airuntime"
	"github.com/ccfos/nightingale/v6/pkg/ginx"
	"github.com/gin-gonic/gin"
)

func chatModelOptions(cfg *models.AILLMConfig) ([]airuntime.Model, error) {
	options := []airuntime.Model{}
	if cfg == nil {
		return options, nil
	}
	options = append(options, airuntime.Model{ID: cfg.Model, Name: cfg.Model})
	if cfg.APIType != airuntime.Provider {
		return options, nil
	}
	store, err := airuntime.Default()
	if err != nil {
		return nil, err
	}
	catalog, err := store.Models(cfg.ExtraConfig.RuntimeConnectionID)
	if err != nil {
		return nil, err
	}
	for _, m := range catalog.Models {
		if m.ID == cfg.Model {
			options[0] = m
		} else {
			options = append(options, m)
		}
	}
	if cfg.Model == "default" {
		options[0].ReasoningEfforts = airuntime.ModelEfforts(catalog.Models, "default")
	}
	return options, nil
}
func selectChatModel(cfg *models.AILLMConfig, selected *models.AssistantModelSelection, options []airuntime.Model) (*models.AILLMConfig, error) {
	if cfg == nil || !cfg.Enabled {
		return nil, fmt.Errorf("chat_model_configuration_unavailable")
	}
	if selected == nil {
		return cfg, nil
	}
	if selected.ConfigID != cfg.Id {
		return nil, fmt.Errorf("chat_model_configuration_changed: refresh model choices")
	}
	for _, option := range options {
		if option.ID == selected.Model {
			copy := *cfg
			copy.Model = selected.Model
			if selected.ReasoningEffort != nil {
				copy.ExtraConfig.ReasoningEffort = *selected.ReasoningEffort
			}
			if copy.ExtraConfig.ReasoningEffort != "" {
				supported := false
				for _, e := range option.ReasoningEfforts {
					if e == copy.ExtraConfig.ReasoningEffort {
						supported = true
					}
				}
				if !supported {
					return nil, fmt.Errorf("reasoning_effort_unsupported: select a supported level for this model")
				}
			}
			return &copy, nil
		}
	}
	return nil, fmt.Errorf("chat_model_unavailable: refresh model choices")
}
func (rt *Router) resolveSelectedChatModel(cfg *models.AILLMConfig, selected *models.AssistantModelSelection) (*models.AILLMConfig, error) {
	options, err := chatModelOptions(cfg)
	if err != nil {
		return nil, fmt.Errorf("chat_model_catalog_unavailable")
	}
	return selectChatModel(cfg, selected, options)
}
func (rt *Router) assistantModels(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	agent, err := models.AIAgentGetByUseCase(rt.Ctx, "chat")
	ginx.Dangerous(err)
	cfg := rt.resolveChatLLMConfig(agent)
	if cfg == nil {
		ginx.NewRender(c).Data(gin.H{"config_id": 0, "models": []airuntime.Model{}}, nil)
		return
	}
	options, err := chatModelOptions(cfg)
	ginx.NewRender(c).Data(gin.H{"config_id": cfg.Id, "default_model": cfg.Model, "default_reasoning_effort": cfg.ExtraConfig.ReasoningEffort, "models": options}, err)
}
