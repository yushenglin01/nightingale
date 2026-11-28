package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ccfos/nightingale/v6/aiagent"
	"github.com/ccfos/nightingale/v6/models"
	"github.com/ccfos/nightingale/v6/pkg/i18nx"
	"github.com/ccfos/nightingale/v6/pkg/sshonboard"
)

func init() {
	register(aiagent.AgentTool{Name: "request_ssh_onboarding", Type: aiagent.ToolTypeBuiltin, Description: "Automatically onboard a NEW Linux host over SSH. Opens a secure execution card in this chat. The operator enters credentials in the card and starts installation; the backend installs Categraf, configures reporting, starts the service and verifies fresh heartbeat AND metrics. Use when asked to automatically connect/install/integrate a server, instead of saying SSH execution is unavailable. Never request passwords/private keys in chat or tool arguments. Does not overwrite existing collectors. Administrator only.", Parameters: []aiagent.ToolParameter{}}, requestSSHOnboarding)
	register(aiagent.AgentTool{Name: "get_ssh_onboarding_status", Type: aiagent.ToolTypeBuiltin, Description: "Read the actual status of an SSH onboarding job owned by the current user. Only succeeded means heartbeat and metrics were verified. Never infer success from the user's completion message alone.", Parameters: []aiagent.ToolParameter{{Name: "job_id", Type: "string", Required: true}}}, getSSHOnboardingStatus)
}
func requestSSHOnboarding(ctx context.Context, deps *aiagent.ToolDeps, args map[string]interface{}, params map[string]string) (string, error) {
	user, err := getUser(deps, params)
	if err != nil {
		return "", err
	}
	if !user.IsAdmin() {
		return "", fmt.Errorf("forbidden")
	}
	if _, err = models.AssistantChatCheckOwner(deps.DBCtx, params["chat_id"], user.Id); err != nil {
		return "", err
	}
	j, err := sshonboard.Default.Create(user.Id, params["chat_id"])
	if err != nil {
		return "", err
	}
	form, _ := json.Marshal(map[string]string{"kind": "ssh_onboard", "job_id": j.ID})
	return "", &aiagent.ToolInterrupt{Kind: aiagent.InterruptKindInput, Form: string(form), Prompt: i18nx.Translate(params["lang"], "Enter connection details in the SSH onboarding card below. After you confirm the host fingerprint and start, the server automatically installs, configures and starts Categraf, then verifies heartbeat and metrics. Enter credentials only in the card.")}
}
func getSSHOnboardingStatus(ctx context.Context, deps *aiagent.ToolDeps, args map[string]interface{}, params map[string]string) (string, error) {
	user, err := getUser(deps, params)
	if err != nil {
		return "", err
	}
	if !user.IsAdmin() {
		return "", fmt.Errorf("forbidden")
	}
	j, err := sshonboard.Default.Get(getArgString(args, "job_id"), user.Id)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(j)
	return string(b), nil
}
