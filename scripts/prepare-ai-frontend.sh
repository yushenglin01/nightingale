#!/usr/bin/env bash
set -euo pipefail
N9E_REPO_ROOT="$(cd -- "$(dirname -- "$0")/.." && pwd)"
N9E_FE_DIR="$N9E_REPO_ROOT/frontend"
N9E_FE_REV="8ce9679a054060e1059140d268bce8cb5af783e5"
N9E_FE_PATCH="$N9E_REPO_ROOT/front/patches/ai-connections.patch"
if [[ ! -d "$N9E_FE_DIR/.git" ]]; then
  git clone https://github.com/n9e/fe.git "$N9E_FE_DIR"
  git -C "$N9E_FE_DIR" checkout --detach "$N9E_FE_REV"
fi
if [[ "$(git -C "$N9E_FE_DIR" rev-parse HEAD)" != "$N9E_FE_REV" ]]; then
  echo "Frontend revision differs from the pinned revision; preserve local work before updating." >&2
  exit 1
fi
if git -C "$N9E_FE_DIR" apply --reverse --check "$N9E_FE_PATCH" 2>/dev/null; then
  echo "AI connection frontend patch is already applied."
else
  git -C "$N9E_FE_DIR" apply --check "$N9E_FE_PATCH"
  git -C "$N9E_FE_DIR" apply "$N9E_FE_PATCH"
fi
echo "Prepared frontend. Run npm ci in frontend, then start Vite with PROXY pointing to Nightingale."
