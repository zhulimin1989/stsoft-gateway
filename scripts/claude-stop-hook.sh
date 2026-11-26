#!/usr/bin/env bash
# claude-stop-hook.sh — see control-server/scripts/claude-stop-hook.sh
# for full doc. Sweeps sibling repos under $CLAUDE_PROJECT_DIR/.. for
# .next-commit-msg markers. Multi-repo workflow supported.

set -e

PARENT="$(dirname "$CLAUDE_PROJECT_DIR")"
[ -d "$PARENT" ] || { echo "claude-stop-hook: parent dir not found" >&2; exit 0; }

PROCESSED=0
for ROOT in "$PARENT"/*; do
    [ -d "$ROOT" ] || continue
    [ -e "$ROOT/.git" ] || continue
    [ -f "$ROOT/.next-commit-msg" ] || continue
    [ -f "$ROOT/scripts/finish-task.sh" ] || {
        echo "claude-stop-hook: $(basename "$ROOT") has .next-commit-msg but no finish-task.sh, skipping" >&2
        continue
    }

    MSG=$(head -n 1 "$ROOT/.next-commit-msg" | tr -d '\r\n')
    rm -f "$ROOT/.next-commit-msg"
    if [ -z "$MSG" ]; then
        echo "claude-stop-hook: $(basename "$ROOT") had empty .next-commit-msg, skipping" >&2
        continue
    fi

    echo "claude-stop-hook: committing in $(basename "$ROOT"): $MSG" >&2
    if (cd "$ROOT" && bash scripts/finish-task.sh --yes "$MSG"); then
        PROCESSED=$((PROCESSED + 1))
    else
        echo "claude-stop-hook: $(basename "$ROOT") finish-task FAILED — left in working tree" >&2
    fi
done

if [ "$PROCESSED" -gt 0 ]; then
    echo "claude-stop-hook: $PROCESSED repo(s) committed + pushed" >&2
fi
exit 0
