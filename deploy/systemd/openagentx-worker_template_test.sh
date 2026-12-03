#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
UNIT_FILE="$SCRIPT_DIR/historical-system/openagentx-worker@.service"
USER_UNIT_FILE="$SCRIPT_DIR/user/openagentx-worker@.service"

grep -Fq 'EnvironmentFile=-/etc/openagentx/workers/%i.env' "$UNIT_FILE"
grep -Fq 'Environment=PATH=' "$UNIT_FILE"
if grep -Fq 'Environment=AGY_GRAFT_CONFIG=' "$UNIT_FILE"; then
  echo 'worker template must not force a global AGY_GRAFT_CONFIG' >&2
  exit 1
fi
if grep -Fq '/home/sky' "$UNIT_FILE"; then
  echo 'worker template must not depend on /home/sky' >&2
  exit 1
fi

grep -Fq 'EnvironmentFile=-%h/.openagentx/workers/%i.env' "$USER_UNIT_FILE"
grep -Fq 'ExecStart=%h/.local/bin/openagentx worker run --config %h/.openagentx/workers/%i.yaml' "$USER_UNIT_FILE"
grep -Fq 'WorkingDirectory=%h' "$USER_UNIT_FILE"
grep -Fq 'Wants=openagentx.service' "$USER_UNIT_FILE"
if grep -Eq '^(Requires|BindsTo|PartOf)=openagentx.service$' "$USER_UNIT_FILE"; then
  echo 'user worker template must not stop resident Workers with the daemon unit' >&2
  exit 1
fi
grep -Fq 'ProtectHome=false' "$USER_UNIT_FILE"
grep -Fq 'ProtectSystem=false' "$USER_UNIT_FILE"
if grep -Eq '(--username|password|token)' "$USER_UNIT_FILE"; then
  echo 'user worker template must not contain credentials' >&2
  exit 1
fi
if grep -Fq '/home/sky' "$USER_UNIT_FILE"; then
  echo 'user worker template must not depend on /home/sky' >&2
  exit 1
fi

ASK_SOCKET="$SCRIPT_DIR/user/openagentx-orchestrator-ask.socket"
ASK_SERVICE="$SCRIPT_DIR/user/openagentx-orchestrator-ask@.service"
grep -Fxq 'ListenStream=%h/.openagentx/run/orchestrator-ask.sock' "$ASK_SOCKET"
grep -Fxq 'SocketMode=0600' "$ASK_SOCKET"
grep -Fxq 'Accept=yes' "$ASK_SOCKET"
grep -Fxq 'ExecStart=%h/.local/bin/openagentx orchestrator-ask-service' "$ASK_SERVICE"
grep -Fxq 'StandardInput=socket' "$ASK_SERVICE"
grep -Fxq 'StandardOutput=socket' "$ASK_SERVICE"
echo "systemd template assertions passed"
