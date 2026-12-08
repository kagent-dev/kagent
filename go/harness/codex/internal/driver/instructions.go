package driver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kagent-dev/kagent/go/harness/internal/utils"
)

// Codex records developer instructions in a thread's history when the thread
// starts and ignores the developerInstructions passed to thread/resume, as
// confirmed against Codex 0.161.0 (config.PinnedCodexVersion). A Session
// upgraded to a revision with other instructions therefore needs them appended
// to its thread. Recheck this when the pinned version changes: a Codex that
// applies them on resume makes the appended message redundant.

// instructionUpdate is the developer message that supersedes the instructions
// a thread already holds.
func instructionUpdate(instruction string) string {
	if strings.TrimSpace(instruction) == "" {
		return "This agent's instructions were withdrawn. The earlier developer instructions no longer apply."
	}
	return "This agent's instructions were updated. The following replace the earlier developer instructions.\n\n" + instruction
}

// currentInstruction is the developer message for a thread with no record of
// the instructions it holds. They may be the configured ones, so the message
// states what applies now without claiming that anything changed.
func currentInstruction(instruction string) string {
	if strings.TrimSpace(instruction) == "" {
		return "This agent currently has no developer instructions. Any earlier developer instructions do not apply."
	}
	return "These are this agent's current developer instructions. They take precedence over any earlier developer instructions.\n\n" + instruction
}

func instructionDigest(instruction string) string {
	sum := sha256.Sum256([]byte(instruction))
	return hex.EncodeToString(sum[:])
}

func (d *ProcessDriver) instructionDigestPath() string {
	return filepath.Join(d.config.PendingDir, "codex-instructions.sha256")
}

// threadInstruction reports whether the thread's history already ends with the
// configured instructions, and whether there is a record of what it holds. A
// thread without a record was started by a release that kept none.
func (d *ProcessDriver) threadInstruction() (held, recorded bool, err error) {
	digest, err := os.ReadFile(d.instructionDigestPath())
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read Codex instruction record: %w", err)
	}
	return string(digest) == instructionDigest(d.config.DeveloperInstruction), true, nil
}

func (d *ProcessDriver) recordThreadInstruction() error {
	if err := utils.ReplacePrivateFile(d.instructionDigestPath(), []byte(instructionDigest(d.config.DeveloperInstruction))); err != nil {
		return fmt.Errorf("record Codex instructions: %w", err)
	}
	return nil
}

// applyInstructionUpdate appends the configured instructions to a resumed
// thread that does not already end with them. A crash before the record is
// written repeats the message, which is harmless.
func (d *ProcessDriver) applyInstructionUpdate(ctx context.Context, client *rpcClient, id int, threadID string) error {
	if d.config.PendingDir == "" {
		return nil
	}
	held, recorded, err := d.threadInstruction()
	if err != nil || held {
		return err
	}
	// TODO(remove-legacy): remove currentInstruction and send instructionUpdate
	// for a thread with no record. Only threads started before instructions were
	// recorded, or interrupted before their first record, have none; removable
	// in release v1.2.x.
	text := currentInstruction(d.config.DeveloperInstruction)
	if recorded {
		text = instructionUpdate(d.config.DeveloperInstruction)
	}
	message := map[string]any{
		"type": "message", "role": "developer",
		"content": []map[string]string{{"type": "input_text", "text": text}},
	}
	if _, err := client.call(ctx, id, "thread/inject_items", map[string]any{"threadId": threadID, "items": []any{message}}, nil); err != nil {
		return err
	}
	return d.recordThreadInstruction()
}
