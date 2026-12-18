package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/metric"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/pkg/logging"
	"github.com/kagent-dev/kagent/go/pkg/telemetry/conv"
)

const (
	summaryRecoveryInterval = time.Minute
	summaryCallTimeout      = 30 * time.Second
	// The lease covers the model call plus reading history and storing the result.
	summaryLease = summaryCallTimeout + 30*time.Second
	// summaryHistoryMessages bounds the history read before the transcript is cut.
	summaryHistoryMessages = 200
	summaryTranscriptChars = 20000
	recapMaxChars          = 2000
	titleMaxWords          = 8
)

const titlePrompt = "Write a title of 3 to 6 words for the chat below. " +
	"Use the language of the chat. Reply with the title only: no quotes and no trailing punctuation.\n\n" +
	"Chat:\n"

const recapPrompt = "Write a recap of one or two short sentences for the person who is reading the chat below: " +
	"where things stand, and what comes next. " +
	`Always address the reader as "you" and refer to the assistant as "I"; never call them "the user". ` +
	`For example: "You asked about X and I answered Y. Next, you could do Z." ` +
	"Use the language of the conversation. " +
	"Reply with plain text only: no markdown, no headings, no lists.\n\n" +
	"Conversation:\n"

type summaryStore interface {
	ClaimDueSessionSummary(context.Context, time.Duration) (*database.SessionSummaryJob, error)
	ListSessionMessages(context.Context, string, int) ([]*a2a.Message, error)
	FinishSessionSummary(context.Context, database.SessionSummaryJob, string) error
	RetrySessionSummary(context.Context, database.SessionSummaryJob) (bool, error)
	ReleaseSessionSummary(context.Context, database.SessionSummaryJob) error
	HasPendingSessionSummary(context.Context) (bool, error)
}

// SummaryModel returns the model's plain-text reply to one prompt.
type SummaryModel interface {
	Generate(ctx context.Context, prompt string) (string, error)
}

// SummaryWorker writes session titles and recaps on every API replica.
// PostgreSQL claims keep one worker per job; lease expiry recovers crashes.
type SummaryWorker struct {
	store         summaryStore
	model         SummaryModel
	wake          <-chan struct{}
	meterProvider metric.MeterProvider
}

var _ manager.LeaderElectionRunnable = (*SummaryWorker)(nil)
var _ manager.Runnable = (*SummaryWorker)(nil)
var _ summaryStore = (*database.Client)(nil)

func NewSummaryWorker(store summaryStore, model SummaryModel, wake <-chan struct{}, provider metric.MeterProvider) *SummaryWorker {
	return &SummaryWorker{store: store, model: model, wake: wake, meterProvider: provider}
}

func (w *SummaryWorker) NeedLeaderElection() bool { return false }

// Start drains due work at startup and after local hints. Recovery scans find
// missed hints; outstanding retries and leases keep a five-second scan.
func (w *SummaryWorker) Start(ctx context.Context) error {
	counter, err := newWorkClaimCounter(ctx, w.meterProvider,
		conv.KagentSessionSummaryClaimed, conv.KagentSessionSummaryClaimedUnit, conv.KagentSessionSummaryClaimedDescription)
	if err != nil {
		return err
	}
	trigger := workStartup
	timer := time.NewTimer(summaryRecoveryInterval)
	defer timer.Stop()
	for ctx.Err() == nil {
		err := w.drain(ctx, counter, trigger)
		delay, next := summaryRecoveryInterval, workRecovery
		if err == nil {
			var pending bool
			pending, err = w.store.HasPendingSessionSummary(ctx)
			if pending {
				delay, next = 5*time.Second, workRetry
			}
		}
		if err != nil && ctx.Err() == nil {
			logging.FromContext(ctx).ErrorContext(ctx, "failed to process session summaries", "error", err)
			delay, next = time.Second, workRetry
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
		case <-timer.C:
			trigger = next
		case <-w.wake:
			trigger = workSignal
		}
	}
	return nil
}

// drain processes due jobs one at a time until none is due.
func (w *SummaryWorker) drain(ctx context.Context, counter metric.Int64Counter, trigger workTrigger) error {
	for ctx.Err() == nil {
		job, err := w.store.ClaimDueSessionSummary(ctx, summaryLease)
		if err != nil || job == nil {
			return err
		}
		recordWorkClaim(ctx, counter, trigger)
		trigger.logRecoveryClaim(ctx, operationSessionSummary, summaryRecoveryInterval, slog.String("session_id", job.SessionID))
		trigger = workBacklog
		if err := w.process(ctx, *job); err != nil {
			logging.FromContext(ctx).ErrorContext(ctx, "session summary attempt failed",
				"session_id", job.SessionID, "kind", job.Kind, "error", err)
		}
	}
	return nil
}

// process stores the result, schedules a retry, or releases the claim on shutdown.
func (w *SummaryWorker) process(ctx context.Context, job database.SessionSummaryJob) error {
	text, err := w.summarize(ctx, job)
	// Bound finalization even if the database is unavailable, and keep it across shutdown.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var finishErr error
	switch {
	case err == nil:
		if finishErr = w.store.FinishSessionSummary(finishCtx, job, text); errors.Is(finishErr, database.ErrConflict) {
			return nil // A superseded claim must not alter newer work.
		}
	case ctx.Err() != nil:
		finishErr = w.store.ReleaseSessionSummary(finishCtx, job)
	default:
		var retired bool
		if retired, finishErr = w.store.RetrySessionSummary(finishCtx, job); retired {
			logging.FromContext(ctx).WarnContext(ctx, "session summary job retired after its last attempt",
				"session_id", job.SessionID, "kind", job.Kind, "attempts", job.Attempt)
		}
	}
	if finishErr != nil {
		return errors.Join(err, fmt.Errorf("failed to persist session summary outcome: %w", finishErr))
	}
	return err
}

func (w *SummaryWorker) summarize(ctx context.Context, job database.SessionSummaryJob) (string, error) {
	messages, err := w.store.ListSessionMessages(ctx, job.SessionID, summaryHistoryMessages)
	if err != nil {
		return "", err
	}
	transcript := buildTranscript(messages, summaryTranscriptChars)
	if transcript == "" {
		return "", errors.New("session has no text to summarize")
	}
	prompt, clean := titlePrompt, cleanTitle
	if job.Kind == database.SessionSummaryRecap {
		prompt, clean = recapPrompt, cleanRecap
	}
	callCtx, cancel := context.WithTimeout(ctx, summaryCallTimeout)
	defer cancel()
	raw, err := w.model.Generate(callCtx, prompt+transcript)
	if err != nil {
		return "", fmt.Errorf("generate %s: %w", job.Kind, err)
	}
	text := clean(raw)
	if text == "" {
		return "", fmt.Errorf("model returned no %s", job.Kind)
	}
	return text, nil
}

// buildTranscript labels each message's text, leaving out thoughts, and keeps
// the latest maxChars characters. Text parts join without a separator, since
// streamed replies arrive as appended chunks; a reply repeated within a task is kept once.
func buildTranscript(messages []*a2a.Message, maxChars int) string {
	var lines []string
	seen := map[string]bool{}
	for _, message := range messages {
		var text strings.Builder
		for _, part := range message.Parts {
			if part != nil && !apia2a.IsThought(part) {
				text.WriteString(part.Text())
			}
		}
		if strings.TrimSpace(text.String()) == "" {
			continue
		}
		label := "Agent"
		if message.Role == a2a.MessageRoleUser {
			label = "User"
		}
		line := label + ": " + strings.TrimSpace(text.String())
		if key := string(message.TaskID) + "\x00" + line; !seen[key] {
			seen[key] = true
			lines = append(lines, line)
		}
	}
	runes := []rune(strings.Join(lines, "\n"))
	if len(runes) > maxChars {
		runes = runes[len(runes)-maxChars:]
	}
	return string(runes)
}

// cleanTitle keeps the first non-empty line of the reply, without control
// characters, quotes, trailing punctuation, or words past titleMaxWords.
func cleanTitle(raw string) string {
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, line)
		words := strings.Fields(strings.Trim(strings.TrimSpace(line), "\"'`“”‘’"))
		if len(words) == 0 {
			continue
		}
		title := strings.Join(words[:min(len(words), titleMaxWords)], " ")
		return strings.TrimSpace(strings.TrimRight(strings.Trim(title, "\"'`“”‘’"), ".,;:!?。"))
	}
	return ""
}

// cleanRecap trims the reply to recapMaxChars characters.
func cleanRecap(raw string) string {
	runes := []rune(strings.TrimSpace(raw))
	return strings.TrimSpace(string(runes[:min(len(runes), recapMaxChars)]))
}
