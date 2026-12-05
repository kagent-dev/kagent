package taskstore

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	sdktaskstore "github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"

	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// Streamed output reaches the caller through the SDK's in-process event queue,
// not through this store, so a delta does not have to be durable before the
// caller sees it. The store therefore keeps consecutive appends to one
// artifact in memory and writes them as a single UpdateTask: when the window
// that started with the first of them ends, when it holds flushEvents updates,
// before any other update of the task, before a read of it, and when its
// execution is cleaned up. Every status change, message and new task is
// written before it is acknowledged, as before. A runtime that dies loses at
// most one window of streamed output, which no caller has seen settled.
//
// Writes of one task stay in SDK order: a window is written before anything
// that follows it, and one mutex covers buffering and writing.
//
// The SDK fences each update with the version the previous one returned. A
// buffered update has no controller version, so the store hands the SDK its
// own versions: the controller version shifted left by versionShift, plus one
// for every update since. They increase with every acknowledged update and
// across controller writes, which keeps the SDK's subscription filter correct.
// Only the store translates them; settlement still uses controller versions.
const (
	// DefaultFlushEvents bounds how many updates one write may combine; the
	// interval's default (250 ms) is KAGENT_TASKSTORE_FLUSH_INTERVAL's.
	DefaultFlushEvents = 64
	// versionShift leaves room for maxFlushEvents local versions per
	// controller version.
	versionShift   = 16
	maxFlushEvents = 1 << 10
)

// taskWrites is the store's view of one task that an execution in this
// process updates.
type taskWrites struct {
	// committed is the controller version of the last write.
	committed int64
	// acknowledged is the last version returned to the SDK.
	acknowledged sdktaskstore.TaskVersion
	pending      *pendingWrite
	// failed is the error of a buffered write that did not commit. The
	// execution that buffered it already records the failure; later updates
	// of the task return it too.
	failed error
}

// pendingWrite is one window of appends to a single artifact.
type pendingWrite struct {
	// ctx is the last buffered update's context without its cancellation: the
	// write completes the updates the SDK already acknowledged to its caller.
	ctx    context.Context
	task   *a2a.Task
	event  *a2a.TaskArtifactUpdateEvent
	events int
	timer  *time.Timer
}

func (s *Store) coalescing() bool {
	return s.flushInterval > 0
}

func localVersion(committed int64) (sdktaskstore.TaskVersion, error) {
	if committed < 0 || committed >= 1<<(63-versionShift) {
		return 0, fmt.Errorf("task version %d is outside the coalescing range", committed)
	}
	return sdktaskstore.TaskVersion(committed << versionShift), nil
}

func committedVersion(version sdktaskstore.TaskVersion) int64 {
	return int64(version) >> versionShift
}

// next returns a version after every one the SDK has seen for the task.
func (w *taskWrites) next() (sdktaskstore.TaskVersion, error) {
	floor, err := localVersion(w.committed)
	if err != nil {
		return 0, err
	}
	w.acknowledged = max(w.acknowledged+1, floor)
	return w.acknowledged, nil
}

// buffer acknowledges an artifact update without writing it, if it joins the
// task's current window or opens a new one. It returns false for updates that
// must be written before they are acknowledged. Callers hold s.mu.
func (s *Store) buffer(ctx context.Context, writes *taskWrites, update *sdktaskstore.UpdateRequest) (bool, sdktaskstore.TaskVersion, error) {
	event, ok := update.Event.(*a2a.TaskArtifactUpdateEvent)
	if !ok || event.Artifact == nil || event.TaskID != update.Task.ID || event.ContextID != update.Task.ContextID {
		return false, 0, nil
	}
	if writes.pending != nil && !writes.pending.join(event) {
		if err := s.flushLocked(update.Task.ID, writes); err != nil {
			return true, 0, err
		}
	}
	if writes.pending == nil {
		pending := &pendingWrite{event: copyArtifactUpdate(event)}
		id := update.Task.ID
		pending.timer = time.AfterFunc(s.flushInterval, func() { s.flushDue(id, pending) })
		writes.pending = pending
	}
	pending := writes.pending
	pending.ctx = context.WithoutCancel(ctx)
	pending.task = update.Task
	pending.events++
	version, err := writes.next()
	if err != nil {
		return true, 0, err
	}
	if pending.events >= s.flushEvents {
		if err := s.flushLocked(update.Task.ID, writes); err != nil {
			return true, 0, err
		}
	}
	return true, version, nil
}

// flushDue writes a window when its interval ends, unless it was written since.
func (s *Store) flushDue(id a2a.TaskID, pending *pendingWrite) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writes := s.tasks[id]
	if writes == nil || writes.pending != pending {
		return
	}
	_ = s.flushLocked(id, writes)
}

// flushLocked writes the task's window as one update. Callers hold s.mu.
func (s *Store) flushLocked(id a2a.TaskID, writes *taskWrites) error {
	pending := writes.pending
	if pending == nil {
		return nil
	}
	writes.pending = nil
	pending.timer.Stop()
	version, err := s.write(pending.ctx, pending.task, pending.event, writes.committed)
	if err != nil {
		writes.failed = err
		recordSaveFailure(pending.ctx)
		logging.FromContext(pending.ctx).ErrorContext(pending.ctx, "write streamed task progress", "task_id", id, "updates", pending.events, "error", err)
		return err
	}
	writes.committed = version
	return nil
}

// release writes what the task still buffers and forgets its versions. The
// SDK reads the task again before it next executes or cancels it.
func (s *Store) release(id a2a.TaskID) error {
	if !s.coalescing() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	writes := s.tasks[id]
	if writes == nil {
		return nil
	}
	delete(s.tasks, id)
	return s.flushLocked(id, writes)
}

// join adds an append to the same artifact to the window. The combined update
// has the same effect on a task as the updates applied in order: their parts
// in order, metadata merged key by key, the first update's artifact fields.
func (p *pendingWrite) join(next *a2a.TaskArtifactUpdateEvent) bool {
	current := p.event
	if !next.Append || next.Artifact.ID != current.Artifact.ID || next.TaskID != current.TaskID || next.ContextID != current.ContextID {
		return false
	}
	current.Artifact.Parts = append(current.Artifact.Parts, next.Artifact.Parts...)
	current.Artifact.Metadata = mergeMetadata(current.Artifact.Metadata, next.Artifact.Metadata)
	current.Metadata = mergeMetadata(current.Metadata, next.Metadata)
	current.LastChunk = next.LastChunk
	return true
}

// copyArtifactUpdate copies what join modifies: the SDK emits the original
// event to subscribers after the store returns.
func copyArtifactUpdate(event *a2a.TaskArtifactUpdateEvent) *a2a.TaskArtifactUpdateEvent {
	artifact := *event.Artifact
	artifact.Parts = slices.Clone(event.Artifact.Parts)
	artifact.Metadata = maps.Clone(event.Artifact.Metadata)
	copied := *event
	copied.Artifact = &artifact
	copied.Metadata = maps.Clone(event.Metadata)
	return &copied
}

func mergeMetadata(into, from map[string]any) map[string]any {
	if from == nil {
		return into
	}
	if into == nil {
		into = make(map[string]any, len(from))
	}
	maps.Copy(into, from)
	return into
}

// CoalesceArtifactUpdates returns the updates the store writes for events
// acknowledged in one window each: consecutive appends to one artifact are
// combined, any other event starts a new update.
func CoalesceArtifactUpdates(events []*a2a.TaskArtifactUpdateEvent) []*a2a.TaskArtifactUpdateEvent {
	var result []*a2a.TaskArtifactUpdateEvent
	var pending *pendingWrite
	for _, event := range events {
		if pending != nil && pending.join(event) {
			continue
		}
		pending = &pendingWrite{event: copyArtifactUpdate(event)}
		result = append(result, pending.event)
	}
	return result
}
