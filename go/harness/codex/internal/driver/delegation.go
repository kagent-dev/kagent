package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Start the read at spawn and keep draining notifications. Only a wait
// returning this child needs its identity, even if the parent spawns more
// children while the read is in flight.
type bindingLookup func() string

func (c *rpcClient) sharedBinding(ctx context.Context, parent, child string, agents []string) bindingLookup {
	id := fmt.Sprintf(`"thread-read-%s"`, uuid.NewString())
	// Keep only the verified role until the wait. A thread snapshot can
	// include other private fields even when its turns are excluded.
	reply := make(chan string, 1)
	c.threadReads.Store(id, func(message rpcMessage) {
		reply <- verifiedBinding(message, parent, child, agents)
	})
	request := rpcMessage{JSONRPC: "2.0", ID: json.RawMessage(id), Method: "thread/read", Trace: traceContextFromContext(ctx)}
	if err := c.write(request, map[string]any{"threadId": child, "includeTurns": false}); err != nil {
		c.threadReads.Delete(id)
		return nil
	}
	return sync.OnceValue(func() string {
		defer c.threadReads.Delete(id)
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(time.Second):
			return ""
		case role := <-reply:
			return role
		}
	})
}

func verifiedBinding(message rpcMessage, parent, child string, agents []string) string {
	var response struct {
		Thread struct{ ID, ParentThreadID, AgentRole string }
	}
	if message.Error != nil || json.Unmarshal(message.Result, &response) != nil {
		return ""
	}
	thread := response.Thread
	if thread.ID != child || thread.ParentThreadID != parent || !slices.Contains(agents, thread.AgentRole) {
		return ""
	}
	return thread.AgentRole
}

type sharedSpawn struct {
	callID  string
	binding bindingLookup
}

type agentState struct {
	Status  string  `json:"status"`
	Message *string `json:"message"`
}

type waitOutcome struct {
	SpawnCallID string  `json:"spawnCallId"`
	Binding     string  `json:"binding"`
	Status      string  `json:"status"`
	Result      *string `json:"result,omitempty"`
	Omitted     string  `json:"omitted,omitempty"`
}

func (t *eventTranslator) recordSpawn(callID, child string) {
	if t.lookupBinding == nil || child == "" || child == t.threadID {
		return
	}
	if t.delegations == nil {
		t.delegations = make(map[string]sharedSpawn)
		t.spawnReceivers = make(map[string]string)
	}
	// An ID and a receiver can each conflict with a different spawn.
	// Remember both even when neither can be attributed.
	previous, reusedID := t.spawnReceivers[callID]
	_, reusedChild := t.delegations[child]
	if reusedID {
		t.delegations[previous] = sharedSpawn{}
	} else {
		t.spawnReceivers[callID] = child
	}
	if reusedID || reusedChild {
		t.delegations[child] = sharedSpawn{}
		return
	}
	t.delegations[child] = sharedSpawn{callID: callID, binding: t.lookupBinding(child)}
}

// wait can return a subset of its targets, or none on timeout. Its operation
// status is independent of each child's status. Only a completed child's
// message is review text. Error messages can contain raw provider responses.
func (t *eventTranslator) waitOutcomes(targets, receivers []string, states map[string]agentState) []waitOutcome {
	var outcomes []waitOutcome
	for i, child := range receivers {
		d := t.delegations[child]
		if d.binding == nil || d.callID != t.spawnedBy[child] || !slices.Contains(targets, child) || slices.Contains(receivers[:i], child) {
			continue
		}
		state := states[child]
		entry := waitOutcome{SpawnCallID: d.callID, Status: state.Status}
		switch state.Status {
		case "completed":
			entry.Result = state.Message
		case "errored", "interrupted", "shutdown", "notFound":
		default:
			continue
		}
		entry.Binding = d.binding()
		if entry.Binding != "" {
			outcomes = append(outcomes, entry)
		}
	}
	return boundedOutcomes(outcomes)
}

// Omit whole results instead of truncating a finding into different text.
// Keep small sibling results when a single large result exceeds the limit.
func boundedOutcomes(outcomes []waitOutcome) []waitOutcome {
	if len(outcomes) == 0 {
		return nil
	}
	data, _ := json.Marshal(outcomes)
	if len(data) <= maxToolPayload {
		return outcomes
	}
	// Divide the budget including the array delimiters and commas. A
	// metadata-only entry can exceed its share if the final array still fits.
	share := (maxToolPayload-1)/len(outcomes) - 1
	for i := range outcomes {
		entry := &outcomes[i]
		raw, _ := json.Marshal(entry)
		if entry.Result != nil && len(raw) > share {
			entry.Result = nil
			entry.Omitted = oversizedPayload
		}
	}
	if data, _ := json.Marshal(outcomes); len(data) > maxToolPayload {
		return nil
	}
	return outcomes
}
