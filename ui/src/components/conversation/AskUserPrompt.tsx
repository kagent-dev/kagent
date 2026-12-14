/**
 * The question an agent stopped to ask, as something the reader can answer.
 *
 * Raw `ask_user` calls and protocol fallback prose are removed at the client
 * boundary. This is therefore the one pending representation and the only one
 * that can end the turn; once answered it becomes a read-only transcript card.
 *
 * ## What it refuses to do
 *
 * - **It does not offer choices for a request it does not understand.** A request
 *   type added after this build is said plainly and the only control offered is the
 *   one that gives it up.
 * - **It does not let the same answer be sent twice.** The runtime refuses the
 *   second, so a control that stayed live would produce a failure the reader caused
 *   by doing the obvious thing.
 * - **It does not send a partial answer.** Every question is answered or none is:
 *   the runtime pairs answers to questions positionally, so a gap silently answers
 *   the wrong question.
 */

import { useMemo, useState } from "react";
import { Alert, Button, Checkbox, Input, Radio, Space } from "antd";
import { useTheme } from "@emotion/react";
import { ArrowLeft, Check, CheckCheck, CircleX, ExternalLink, Send, X } from "lucide-react";
import type { HitlTool, PendingRequest, ToolApprovalDecision, URLElicitationAction } from "@/api";
import { ApprovalButton } from "./ApprovalButton";
import { APPROVAL_NESTED_PADDING, ToolApprovalCard } from "./ToolApprovalCard";
import { denyReasonId } from "./toolRuns";

/** The server's message and its link. The URL was validated when the request was read. */
function URLElicitationLink({ elicitation }: { elicitation: NonNullable<HitlTool["urlElicitation"]> }) {
  return (
    <div data-testid="conversation-url-elicitation">
      {elicitation.message ? <div>{elicitation.message}</div> : null}
      <a href={elicitation.url} target="_blank" rel="noopener noreferrer">
        <ExternalLink size={13} /> Open link
      </a>
    </div>
  );
}

// A column that never grows past its container: long words and choice labels wrap.
const fitsColumn = {
  display: "grid",
  gridTemplateColumns: "minmax(0, 1fr)",
  overflowWrap: "anywhere",
  "& .ant-radio-wrapper, & .ant-checkbox-wrapper": { whiteSpace: "normal" },
} as const;

export function AskUserPrompt({
  request,
  isBusy,
  onAnswer,
  onToolApproval,
  onUrlElicitation,
  onDismiss,
  onAnswered,
}: {
  request: PendingRequest;
  /** A turn is in flight — the answer is on its way, or something else is. */
  isBusy: boolean;
  onAnswer: (answers: readonly string[][]) => void;
  onToolApproval: (decisions: readonly ToolApprovalDecision[]) => void;
  onUrlElicitation: (action: URLElicitationAction) => void;
  onDismiss: () => void;
  /**
   * The answer has gone, and the caret belongs somewhere else now.
   *
   * This field exists only because the composer could not end the turn; once it has,
   * the next thing typed is an ordinary message. Leaving the caret in a field that is
   * now disabled makes the reader find the composer with the mouse to carry on.
   */
  onAnswered?: () => void;
}) {
  const theme = useTheme();

  /*
   * One entry per question, in the order they were asked.
   *
   * Positional, because that is how the runtime pairs them — the answers array is
   * matched to the questions array by index and nothing correlates them otherwise.
   * Keeping the shape identical from here to the wire is what stops an answer
   * arriving against the wrong question.
   */
  const questions = request.kind === "ask_user" ? request.questions : [];
  const [answers, setAnswers] = useState<string[][]>(() => questions.map(() => []));
  const [toolDecisions, setToolDecisions] = useState<Map<string, boolean>>(
    () => new Map(),
  );
  const [rejectionReasons, setRejectionReasons] = useState<Map<string, string>>(
    () => new Map(),
  );
  const [isSent, setSent] = useState(false);

  const answered = useMemo(
    () => questions.length > 0 && answers.every((answer) => answer.length > 0),
    [questions.length, answers],
  );

  const setAnswer = (index: number, value: string[]) =>
    setAnswers((current) => current.map((entry, at) => (at === index ? value : entry)));

  /*
   * One question, answered in prose.
   *
   * The case where this panel is a single text field, which is the only shape where
   * Enter can mean "send": with two questions it would send the one still being
   * filled in, and against choices there is nothing to press Enter in.
   */
  const isSoleTextQuestion =
    questions.length === 1 && questions[0].choices.length === 0;

  function submit() {
    if (!answered || isSent || isBusy) return;
    setSent(true);
    onAnswer(answers);
    onAnswered?.();
  }

  function approveTools() {
    if (request.kind !== "tool_approval" || isSent || isBusy) return;
    setSent(true);
    onToolApproval(request.tools.map((tool) => ({ id: tool.id, approved: true })));
    onAnswered?.();
  }

  function setToolDecision(id: string, approved: boolean) {
    if (isSent || isBusy) return;
    setToolDecisions((current) => new Map(current).set(id, approved));
  }

  function clearToolDecision(id: string) {
    if (isSent || isBusy) return;
    const drop = <T,>(current: Map<string, T>) => {
      const next = new Map(current);
      next.delete(id);
      return next;
    };
    setToolDecisions(drop);
    setRejectionReasons(drop);
  }

  function setRejectionReason(id: string, reason: string) {
    setRejectionReasons((current) => new Map(current).set(id, reason));
  }

  function submitToolDecisions() {
    if (request.kind !== "tool_approval" || isSent || isBusy) return;
    if (!request.tools.every((tool) => toolDecisions.has(tool.id))) return;
    setSent(true);
    onToolApproval(
      request.tools.map((tool) => {
        const approved = toolDecisions.get(tool.id)!;
        const rejectionReason = rejectionReasons.get(tool.id)?.trim();
        return {
          id: tool.id,
          approved,
          ...(!approved && rejectionReason ? { rejectionReason } : {}),
        };
      }),
    );
    onAnswered?.();
  }

  function answerUrlElicitation(action: URLElicitationAction) {
    if (request.kind !== "url_elicitation" || isSent || isBusy) return;
    setSent(true);
    onUrlElicitation(action);
    onAnswered?.();
  }

  const discard = (
    <Button size="small" data-testid="conversation-dismiss-question" onClick={onDismiss}>
      {request.kind === "tool_approval" || request.kind === "url_elicitation"
        ? "Cancel request"
        : "Discard the question"}
    </Button>
  );

  if (request.kind === "url_elicitation") {
    return (
      <Alert
        type="info"
        icon={<ExternalLink size={18} />}
        showIcon
        data-testid="conversation-awaiting-reply"
        data-kind="url_elicitation"
        title={`${request.server || "An MCP server"} asks you to open a link to continue`}
        description={
          <div css={{ display: "grid", gap: theme.space(3), marginBlockStart: theme.space(2) }}>
            <URLElicitationLink elicitation={request} />
            <Space size={8} wrap>
              <Button
                type="primary"
                size="small"
                data-testid="conversation-url-elicitation-accept"
                disabled={isSent || isBusy}
                onClick={() => answerUrlElicitation("accept")}
              >
                I've finished
              </Button>
              <Button
                size="small"
                data-testid="conversation-url-elicitation-decline"
                disabled={isSent || isBusy}
                onClick={() => answerUrlElicitation("decline")}
              >
                Decline
              </Button>
              {discard}
            </Space>
          </div>
        }
      />
    );
  }

  if (request.kind === "tool_approval") {
    const isSingle = request.tools.length === 1;
    const isLocked = isSent || isBusy;
    const rows = request.tools.map((tool) => {
      const approved = toolDecisions.get(tool.id);
      return { tool, decision: approved === undefined ? undefined : { id: tool.id, approved } };
    });
    const single = request.tools[0];
    const actions = isSingle ? (
      toolDecisions.get(single.id) === false ? (
        <>
          <ApprovalButton
            kind="neutral"
            icon={<ArrowLeft size={14} aria-hidden />}
            disabled={isLocked}
            onClick={() => {
              setToolDecisions(new Map());
              setRejectionReasons(new Map());
            }}
          >
            Back
          </ApprovalButton>
          <ApprovalButton kind="danger" data-testid="conversation-approval-submit" icon={<Send size={14} aria-hidden />} disabled={isLocked} onClick={submitToolDecisions}>
            Send rejection
          </ApprovalButton>
        </>
      ) : (
        <>
          <ApprovalButton
            data-testid="conversation-approval-reject"
            icon={<X size={14} aria-hidden />}
            disabled={isLocked}
            onClick={() => setToolDecision(single.id, false)}
          >
            Reject
          </ApprovalButton>
          <ApprovalButton
            kind="primary"
            data-testid="conversation-approval-approve"
            icon={<Check size={14} aria-hidden />}
            disabled={isLocked}
            onClick={approveTools}
          >
            {single.urlElicitation ? "I've finished" : "Approve"}
          </ApprovalButton>
        </>
      )
    ) : (
      <ApprovalButton
        kind="primary"
        data-testid="conversation-approval-submit"
        disabled={isLocked || !request.tools.every((tool) => toolDecisions.has(tool.id))}
        icon={<CheckCheck size={14} aria-hidden />}
        onClick={submitToolDecisions}
      >
        Submit decisions
      </ApprovalButton>
    );
    return (
      <ToolApprovalCard
        testId="conversation-awaiting-reply"
        dataKind="tool_approval"
        rows={rows}
        askedBy={request.askedBy}
        controls={{
          decide: setToolDecision,
          isLocked,
          clear: clearToolDecision,
          reset: () => {
            setToolDecisions(new Map());
            setRejectionReasons(new Map());
          },
          rowExtra: (tool) =>
            tool.urlElicitation ? (
              <div css={{ display: "grid", gap: theme.space(1), padding: APPROVAL_NESTED_PADDING, fontSize: 13 }}>
                <div>{tool.urlElicitation.server || "An MCP server"} asks you to open a link; approve once you have finished there.</div>
                <URLElicitationLink elicitation={tool.urlElicitation} />
              </div>
            ) : null,
          reasonField: (tool) => (
            <Input.TextArea
              allowClear
              // A softer edge at rest than a main field; hover and focus keep theirs.
              css={{ "&&&:not(:hover):not(:focus-within)": { borderColor: theme.color.border } }}
              data-testid={`conversation-approval-reason-${tool.id}`}
              id={denyReasonId(tool.id)}
              aria-label={`Deny reason for ${tool.name || "tool"}`}
              autoFocus={isSingle}
              autoSize={{ minRows: 1, maxRows: 4 }}
              maxLength={1000}
              disabled={isLocked}
              placeholder="Optional"
              value={rejectionReasons.get(tool.id) ?? ""}
              onChange={(event) => setRejectionReason(tool.id, event.target.value)}
            />
          ),
          secondary: (
            <ApprovalButton kind="neutral" data-testid="conversation-dismiss-question" icon={<CircleX size={14} aria-hidden />} onClick={onDismiss}>
              Cancel request
            </ApprovalButton>
          ),
          actions,
        }}
      />
    );
  }

  if (request.kind !== "ask_user" || questions.length === 0) {
    /*
     * Something is being asked and this build cannot render it.
     *
     * A turn parked without a request shape this build understands. The question
     * may exist only as prose and carry no correlation id, so no answer can be
     * routed to it.
     */
    return (
      <Alert
        type="info"
        showIcon
        data-testid="conversation-awaiting-reply"
        data-kind={request.kind}
        title="The agent asked you something and is waiting"
        description="Its question is in the conversation above. This build cannot offer you its choices — the turn was started without the extension that carries them, so there is nothing to answer against. Reply in a new conversation, or discard the question."
        action={discard}
      />
    );
  }

  return (
    <Alert
      type="info"
      showIcon
      data-testid="conversation-awaiting-reply"
      data-kind="ask_user"
      title={
        request.askedBy
          ? `${request.askedBy} asked you something and is waiting`
          : "The agent asked you something and is waiting"
      }
      description={
        <div css={[fitsColumn, { gap: theme.space(4), marginBlockStart: theme.space(2) }]}>
          {questions.map((question, index) => (
            <div key={`${question.question}-${index}`} css={[fitsColumn, { gap: theme.space(2) }]}>
              <div data-testid="conversation-question" css={{ fontWeight: 500 }}>
                {question.question}
              </div>

              {question.choices.length === 0 ? (
                // No choices offered means the agent wants prose. Answering in the
                // composer would open a new turn, so the field belongs here.
                <Input
                  data-testid={`conversation-answer-text-${index}`}
                  disabled={isSent || isBusy}
                  /* The question arrived while the reader was elsewhere on the page,
                     and the one thing to do about it is type in here. Only when this
                     is the whole panel: with several questions, taking the caret
                     would be choosing which one they answer first. */
                  autoFocus={isSoleTextQuestion}
                  value={answers[index]?.[0] ?? ""}
                  onChange={(event) =>
                    setAnswer(index, event.target.value === "" ? [] : [event.target.value])
                  }
                  onPressEnter={
                    isSoleTextQuestion
                      ? (event) => {
                          // Prevented, or the Enter also reaches whatever this panel
                          // sits inside and the page acts on it twice.
                          event.preventDefault();
                          submit();
                        }
                      : undefined
                  }
                  placeholder="Your answer"
                />
              ) : question.multiple ? (
                <Checkbox.Group
                  data-testid={`conversation-choices-${index}`}
                  disabled={isSent || isBusy}
                  value={answers[index]}
                  onChange={(value) => setAnswer(index, value as string[])}
                >
                  <Space orientation="vertical" size={4}>
                    {question.choices.map((choice) => (
                      <Checkbox key={choice} value={choice}>
                        {choice}
                      </Checkbox>
                    ))}
                  </Space>
                </Checkbox.Group>
              ) : (
                <Radio.Group
                  data-testid={`conversation-choices-${index}`}
                  disabled={isSent || isBusy}
                  value={answers[index]?.[0]}
                  onChange={(event) => setAnswer(index, [event.target.value as string])}
                >
                  <Space orientation="vertical" size={4}>
                    {question.choices.map((choice) => (
                      <Radio key={choice} value={choice}>
                        {choice}
                      </Radio>
                    ))}
                  </Space>
                </Radio.Group>
              )}
            </div>
          ))}

          <Space size={8} wrap>
            <Button
              type="primary"
              size="small"
              data-testid="conversation-answer-send"
              // Every question or none: an answers array with a gap in it is paired
              // positionally against the questions and answers the wrong one.
              disabled={!answered || isSent || isBusy}
              onClick={submit}
            >
              {questions.length > 1 ? "Send answers" : "Send answer"}
            </Button>
            {discard}
          </Space>
        </div>
      }
    />
  );
}
