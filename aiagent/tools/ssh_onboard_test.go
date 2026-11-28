package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ccfos/nightingale/v6/aiagent"
	"github.com/ccfos/nightingale/v6/models"
	"github.com/stretchr/testify/require"
)

func TestSSHOnboardToolRequiresAdminAndOwnedChat(t *testing.T) {
	deps := newResourceTestDeps(t, &models.AssistantChatRow{})
	require.NoError(t, models.AssistantChatSet(deps.DBCtx, models.AssistantChat{ChatID: "ssh-tool-test", UserID: 1}))
	_, err := requestSSHOnboarding(context.Background(), deps, nil, map[string]string{"user_id": "2", "chat_id": "ssh-tool-test"})
	require.ErrorContains(t, err, "forbidden")
	_, err = requestSSHOnboarding(context.Background(), deps, nil, map[string]string{"user_id": "1", "chat_id": "missing"})
	require.Error(t, err)
	_, err = requestSSHOnboarding(context.Background(), deps, map[string]interface{}{"password": "model-must-not-control-this"}, map[string]string{"user_id": "1", "chat_id": "ssh-tool-test"})
	var interrupt *aiagent.ToolInterrupt
	require.ErrorAs(t, err, &interrupt)
	require.Equal(t, aiagent.InterruptKindInput, interrupt.Kind)
	var form map[string]string
	require.NoError(t, json.Unmarshal([]byte(interrupt.Form), &form))
	require.Equal(t, "ssh_onboard", form["kind"])
	require.NotEmpty(t, form["job_id"])
	require.NotContains(t, interrupt.Form, "model-must-not-control-this")
	out, err := getSSHOnboardingStatus(context.Background(), deps, map[string]interface{}{"job_id": form["job_id"]}, map[string]string{"user_id": "1"})
	require.NoError(t, err)
	require.Contains(t, out, `"phase":"pending"`)
	_, err = getSSHOnboardingStatus(context.Background(), deps, map[string]interface{}{"job_id": form["job_id"]}, map[string]string{"user_id": "2"})
	require.Error(t, err)
}
