package tools

import (
	"context"
	"encoding/json"
	"github.com/ccfos/nightingale/v6/aiagent"
	"github.com/ccfos/nightingale/v6/models"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestSSHOpsToolOwnershipAndCredentialIsolation(t *testing.T) {
	deps := newResourceTestDeps(t, &models.AssistantChatRow{})
	require.NoError(t, models.AssistantChatSet(deps.DBCtx, models.AssistantChat{ChatID: "ssh-ops-test", UserID: 1}))
	for _, params := range []map[string]string{{"user_id": "2", "chat_id": "ssh-ops-test"}, {"user_id": "1", "chat_id": "missing"}} {
		_, e := requestSSHAccess(context.Background(), deps, nil, params)
		require.Error(t, e)
	}
	params := map[string]string{"user_id": "1", "chat_id": "ssh-ops-test"}
	_, e := requestSSHAccess(context.Background(), deps, map[string]interface{}{"password": "model-secret", "approved": true}, params)
	var interrupt *aiagent.ToolInterrupt
	require.ErrorAs(t, e, &interrupt)
	require.NotContains(t, interrupt.Form, "model-secret")
	var form map[string]string
	require.NoError(t, json.Unmarshal([]byte(interrupt.Form), &form))
	require.Equal(t, "ssh_access", form["kind"])
	out, e := listSSHSessions(context.Background(), deps, nil, params)
	require.NoError(t, e)
	require.Contains(t, out, form["job_id"])
	_, e = sshDiagnose(context.Background(), deps, map[string]interface{}{"session_id": form["job_id"], "action": "overview"}, params)
	require.Error(t, e, "a pending card is not SSH authorization")
}
