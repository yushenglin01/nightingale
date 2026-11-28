package router

import (
	"github.com/ccfos/nightingale/v6/models"
	"github.com/ccfos/nightingale/v6/pkg/airuntime"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestChatModelSelectionIsScopedAndDoesNotMutateDefault(t *testing.T) {
	cfg := &models.AILLMConfig{Id: 7, Enabled: true, Model: "model-a"}
	options := []airuntime.Model{{ID: "model-a"}, {ID: "model-b"}}
	got, err := selectChatModel(cfg, &models.AssistantModelSelection{ConfigID: 7, Model: "model-b"}, options)
	require.NoError(t, err)
	require.Equal(t, "model-b", got.Model)
	require.Equal(t, "model-a", cfg.Model)
	_, err = selectChatModel(cfg, &models.AssistantModelSelection{ConfigID: 8, Model: "model-b"}, options)
	require.Error(t, err)
	_, err = selectChatModel(cfg, &models.AssistantModelSelection{ConfigID: 7, Model: "hidden"}, options)
	require.Error(t, err)
	cfg.Enabled = false
	_, err = selectChatModel(cfg, nil, options)
	require.Error(t, err)
}

func TestChatReasoningOverrideAndInheritance(t *testing.T) {
	cfg := &models.AILLMConfig{Id: 7, Enabled: true, Model: "a", ExtraConfig: models.LLMExtraConfig{ReasoningEffort: "high"}}
	options := []airuntime.Model{{ID: "a", ReasoningEfforts: []string{"low", "high"}}, {ID: "b", ReasoningEfforts: []string{"low"}}}
	low := "low"
	got, err := selectChatModel(cfg, &models.AssistantModelSelection{ConfigID: 7, Model: "a", ReasoningEffort: &low}, options)
	require.NoError(t, err)
	require.Equal(t, "low", got.ExtraConfig.ReasoningEffort)
	require.Equal(t, "high", cfg.ExtraConfig.ReasoningEffort)
	got, err = selectChatModel(cfg, &models.AssistantModelSelection{ConfigID: 7, Model: "a"}, options)
	require.NoError(t, err)
	require.Equal(t, "high", got.ExtraConfig.ReasoningEffort)
	_, err = selectChatModel(cfg, &models.AssistantModelSelection{ConfigID: 7, Model: "b"}, options)
	require.Error(t, err)
	empty := ""
	got, err = selectChatModel(cfg, &models.AssistantModelSelection{ConfigID: 7, Model: "b", ReasoningEffort: &empty}, options)
	require.NoError(t, err)
	require.Empty(t, got.ExtraConfig.ReasoningEffort)
}
