package models

import (
	"github.com/ccfos/nightingale/v6/pkg/chatgpt"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestSubscriptionConfigValidation(t *testing.T) {
	valid := func() AILLMConfig {
		return AILLMConfig{Name: "Subscription", APIType: chatgpt.Provider, Model: "account-model", ExtraConfig: LLMExtraConfig{SubscriptionAccountID: "account"}}
	}
	a := valid()
	require.NoError(t, a.Verify())
	for _, mutate := range []func(*AILLMConfig){
		func(a *AILLMConfig) { a.APIURL = "https://other.test" },
		func(a *AILLMConfig) { a.APIKey = "key" },
		func(a *AILLMConfig) { a.ExtraConfig.SubscriptionAccountID = "" },
		func(a *AILLMConfig) { a.ExtraConfig.SkipTLSVerify = true },
		func(a *AILLMConfig) { a.ExtraConfig.CustomHeaders = map[string]string{"Authorization": "key"} },
		func(a *AILLMConfig) { a.ExtraConfig.MaxTokens = new(int) },
		func(a *AILLMConfig) { a.ExtraConfig.Temperature = new(float64) },
		func(a *AILLMConfig) { a.ExtraConfig.CustomParams = map[string]any{"store": true} },
	} {
		a := valid()
		mutate(&a)
		require.Error(t, a.Verify())
	}
	a = valid()
	a.APIType = "openai"
	a.APIURL = chatgpt.Resource
	require.ErrorContains(t, a.Verify(), "api_key is required")
}
