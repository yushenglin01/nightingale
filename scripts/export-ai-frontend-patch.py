#!/usr/bin/env python3
"""Export the scoped frontend source changes without a nested Git submodule."""
from pathlib import Path
import subprocess

root = Path(__file__).resolve().parent.parent
frontend = root / "frontend"
scopes = ["src/utils/runtimeModels.ts", "src/components/AiChatNG/ReasoningControl.tsx", "src/components/AiChatNG/ReasoningControl.test.tsx", "src/components/AiChatNG/ModelSelector.tsx", "src/components/AiChatNG/ModelSelector.test.tsx", "src/components/AiChatNG/ChatPanel.tsx", "src/components/AiChatNG/ChatPanel.test.tsx", "src/components/AiChatNG/types.ts", "src/pages/targets/TargetMetaDrawer", "src/pages/sshHosts", "src/routers/index.tsx", "src/components/SideMenu/menu.tsx", "src/components/SideMenu/index.tsx", "src/components/SideMenu/locale", "src/pages/nightingaleAI/index.tsx", "src/components/AiChatNG/locale", "src/components/AiChatNG/ContentRenderer/SSHOpsContent.tsx", "src/components/AiChatNG/ContentRenderer/SSHOpsContent.test.tsx", "src/pages/aiConfig/llmConfigs", "scripts/check-ai-config-types.cjs", "src/components/AiChatNG/ContentRenderer/FormSelectContentBlock.tsx", "src/components/AiChatNG/ContentRenderer/SSHOnboardContent.tsx", "src/components/AiChatNG/ContentRenderer/SSHOnboardContent.test.tsx"]
scopes += [
    "src/components/AiChatNG/services.ts",
    "src/components/SideMenu/Header.tsx",
    "public/image/starscope-icon.svg",
    "public/image/starscope-logo.svg",
    "src/components/AiChatNG/FlashAiButton.tsx",
    "src/components/AiChatNG/MessageBlocks.tsx",
    "src/pages/dashboard/Editor/Options/AiButton/index.tsx",
    "src/pages/dashboard/Renderer/Renderer/AiButton/index.tsx",
    "src/pages/dashboard/Renderer/Renderer/AiButton/index.test.tsx",
    "src/App.tsx",
    "src/components/AiChatNG/GlobalAssistant.tsx",
    "src/components/AiChatNG/hostContext.ts",
    "src/components/AiChatNG/TaskHistory.tsx",
    "src/components/AiChatNG/TaskHistory.test.tsx",
    "src/components/AiChatNG/TaskLog.tsx",
    "src/components/AiChatNG/taskServices.ts",
    "src/components/AiChatNG/assistant.less",
    "src/components/AiChatNG/usePersistentDraft.ts",
    "src/components/AiChatNG/usePersistentDraft.test.tsx",
    "src/components/AiChatNG/context.tsx",
    "src/components/AiChatNG/context.button.test.tsx",
    "src/components/AiChatNG/ToolsBar.tsx",
    "src/components/AiChatNG/AiChatContainer.tsx",
    "src/components/AiChatNG/index.tsx",
    "src/components/AiChatNG/components/FloatingPanel/index.tsx",
    "index.html",
    "src/main.tsx",
    "src/components/pageLayout/PageLayoutWithTabs/index.tsx",
    "src/components/pageLayout/PageLayoutWithTabs/DocLink.test.ts",
    "src/components/pageLayout/locale",
    "src/pages/landing",
    "src/pages/login/index.tsx",
    "src/pages/login/login.less",
    "src/pages/help/NotificationSettings/Webhooks.tsx",
    "src/pages/help/NotificationSettings/locale",
    "src/utils/flashcatFrom.ts",
    "src/utils/flashcatFrom.test.ts",
]

patch = subprocess.check_output(["git", "diff", "--binary", "--", *scopes], cwd=frontend)
untracked = subprocess.check_output(["git", "ls-files", "--others", "--exclude-standard", "-z", "--", *scopes], cwd=frontend)
for raw in untracked.split(b"\0"):
    if not raw:
        continue
    name = raw.decode()
    result = subprocess.run(["git", "diff", "--no-index", "--binary", "--", "/dev/null", name], cwd=frontend, capture_output=True)
    if result.returncode not in (0, 1):
        raise RuntimeError(f"Cannot export {name}")
    patch += result.stdout
destination = root / "front/patches/ai-connections.patch"
destination.parent.mkdir(parents=True, exist_ok=True)
destination.write_bytes(patch)
subprocess.run(["git", "apply", "--reverse", "--check", str(destination)], cwd=frontend, check=True)
print(f"Exported and verified {destination}")
