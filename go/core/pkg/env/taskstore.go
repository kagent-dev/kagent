package env

import "time"

// Runtime TaskStore client. Streamed output reaches callers before it is
// stored; these bound how much of it a runtime keeps in memory.
var (
	TaskStoreFlushInterval = RegisterDurationVar(
		"KAGENT_TASKSTORE_FLUSH_INTERVAL",
		250*time.Millisecond,
		"Longest time a runtime keeps streamed artifact updates before writing them to the controller as one update. 0s writes every update before acknowledging it. Status changes, messages and task boundaries are always written at once.",
		ComponentAgentRuntime,
	)
	TaskStoreFlushEvents = RegisterIntVar(
		"KAGENT_TASKSTORE_FLUSH_EVENTS",
		64,
		"Most streamed artifact updates a runtime combines into one controller write, from 1 to 1024.",
		ComponentAgentRuntime,
	)
)
