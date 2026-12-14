import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { useHref, useLocation, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { Alert, Button, Tooltip } from "antd";
import { FileText, Share2 } from "lucide-react";
import { useTheme } from "@emotion/react";
import toast from "react-hot-toast";
import { ConversationComposer, type ConversationComposerHandle } from "@/components/conversation/ConversationComposer";
import { QueuedMessages, type QueuedMessage } from "@/components/conversation/QueuedMessages";
import { sentHistory } from "@/components/conversation/messageHistory";
import { queuedMessageStore } from "@/components/conversation/queuedMessageStore";
import { ShareDialog, type ShareForkSource } from "@/components/conversation/ShareDialog";
import { sharedSnapshotName } from "@/components/conversation/snapshotLabel";
import { AgentRail } from "@/components/agent/AgentRail";
import { iconControlStyles } from "@/components/agent/controlStyles";
import { AgentContextPanel } from "@/components/conversation/AgentContextPanel";
import { AgentContextAside } from "@/components/conversation/AgentContextAside";
import { agentSurfaceMain, agentSurfaceRow, agentSurfaceToFoot } from "@/components/conversation/agentSurface";
import { ConversationDetailsModal } from "@/components/conversation/ConversationDetailsModal";
import { SnapshotDetailsModal } from "@/components/conversation/SnapshotDetailsModal";
import { SnapshotRenameDialog } from "@/components/conversation/SnapshotRenameDialog";
import { ConversationTranscript } from "@/components/conversation/ConversationTranscript";
import { TaskPushNotificationsModal } from "@/components/conversation/TaskPushNotificationsModal";
import { isLifecycleBusy, isRuntimeLost } from "@/components/conversation/lifecycleReading";
import { CONVERSATION_DETAILS_PARAM, paths } from "@/router/routes";
import {
  ApiError,
  apiClient,
  bareName,
  canForkFrom,
  useAgentInstance,
  useAgentRuntime,
  useSiblingConversations,
  useConversation,
} from "@/api";
import { autoTitleFrom } from "@/components/agent-instances/instanceLabels";
import { useLiveTranscript } from "@/api/hooks/useLiveTranscript";
import { useInvalidateConversations } from "@/api/hooks/useInvalidateConversations";
import { useCheckpoints } from "@/api/hooks/useCheckpoints";
import type { AgentInstance, Checkpoint, ConversationMessage } from "@/api";
import { checkpointsByMessage } from "@/components/conversation/messageCheckpoints";
import { messageSummary } from "@/components/conversation/messageText";
import { DiscoveredToolsProvider, useAgentDiscoveredTools } from "@/components/conversation/toolRuns";
import { handOffFirstMessage, LinkFile, mediaTypeOf, peekFirstMessage, takeFirstMessage, type FirstMessage } from "@/api/conversation/attachments";
import { useConversationUrl } from "@/components/agent/agentUrl";
import { isMockMode } from "@/api/config";
import { randomId } from "@/api/randomId";

/**
 * What the not-ready alert says about a conversation that cannot take a message.
 *
 * Read from the stored Session alone. A pending crash recovery and a runtime that is
 * gone are both FAILED, and only the operation and failure reason tell them apart.
 */
function notReadyCopy(
  instance: AgentInstance,
  canFork: boolean,
): { title: string; description: string } {
  if (isRuntimeLost(instance)) {
    return {
      title: "This conversation's runtime cannot be recovered",
      description: [
        instance.failure?.message,
        canFork
          ? "Start another conversation, or fork a saved snapshot from the transcript. This one can still be read."
          : "Start another conversation. This one can still be read.",
      ].filter(Boolean).join(" "),
    };
  }
  if (instance.operation === "revert") {
    return {
      title: "Recovering this conversation after a crash",
      description:
        "The agent's runtime crashed and is being restored from its last snapshot. The agent accepts messages again once that finishes, and does not remember messages sent after that snapshot. If recovery does not finish, select Recover to try again.",
    };
  }
  return {
    title: `This conversation is ${instance.state}, so the agent cannot answer`,
    description:
      instance.failure?.message ||
      "The agent accepts messages once this conversation is ready. You can also start another conversation.",
  };
}

/**
 * How often the instance is re-read while it is doing something.
 *
 * A lifecycle operation on this cluster takes seconds rather than milliseconds —
 * a template's actor reached ready in about twelve — so a second is fast enough to
 * catch a stage and slow enough that a long answer is not a hundred round trips.
 */
const LIFECYCLE_POLL_MS = 1_000;

/**
 * The conversation with one agent.
 *
 * ## There is no session id here
 *
 * An `AgentInstance` owns the conversation's context and isolated history.
 * `ListTasks` scoped to the instance returns its
 * transcript — so `/agents/:id/conversation` is the whole address, and there is
 * nothing to put in a session segment.
 *
 * That is also why "New conversation" in the rail *creates* rather than navigates: another
 * conversation with the same agent is another instance of the same
 * Agent definition, and the siblings of this instance are the other
 * conversations you have had with it.
 *
 * ## Sharing
 *
 * A share is over the instance, because the instance is the conversation. The gRPC
 * interceptor validates its `X-Share-Token`, and the A2A gateway authorises access
 * to that same instance as the share's owner.
 */
/** Boundaries saved on this page, and the conversation they were saved in. */
interface SavedMarks {
  conversation?: string;
  marks: ReadonlyMap<string, string>;
}

/** Stable, so a page with nothing saved does not re-derive its marks every render. */
const NO_MARKS: SavedMarks = { marks: new Map() };
const EMPTY_QUEUE: QueuedMessage[] = [];

const forgetRefusedHead = (conversationId: string) => (current: ReadonlyMap<string, string>) => {
  const next = new Map(current);
  next.delete(conversationId);
  return next;
};

/** The first message as the reader's own bubble, drawn the way a send draws it. */
function startingMessageFor({ text, files }: FirstMessage): ConversationMessage {
  return {
    id: "starting-message",
    role: "user",
    parts: [
      ...(text ? [{ kind: "text" as const, text }] : []),
      ...files
        .filter((file) => !(file instanceof LinkFile))
        .map((file) => ({ kind: "file" as const, name: file.name, mediaType: mediaTypeOf(file), size: file.size, blob: file })),
    ],
    createdAt: new Date().toISOString(),
  };
}

export function AgentConversationPage() {
  const theme = useTheme();
  const navigate = useNavigate();
  const { id } = useParams();
  const location = useLocation();
  // Includes the base path, so it compares with `window.location`.
  const here = useHref(location.pathname);

  const instance = useAgentInstance(id);
  /*
   * The caller's conversations, for the rail's list of siblings.
   * Read here because this page creates and deletes them, so it refreshes the list.
   */
  const instances = useSiblingConversations(id);
  // Already in the list when arriving from a new conversation, so the agent panel stays up while this loads.
  const listedAgent = instances.data?.find((row) => row.id === id)?.agent;
  const agent = instance.data?.agent;
  const runtime = useAgentRuntime(agent);
  const discoveredTools = useAgentDiscoveredTools(agent ?? listedAgent);
  const canAttach = runtime === undefined ? undefined : runtime === "kagent";
  const contextId = instance.data?.contextId;
  const conversationRef = useMemo(
    () => (id && agent ? { id, agent, contextId } : undefined),
    [id, agent, contextId],
  );
  const conversation = useConversation(conversationRef);
  const conversationPhase = conversation.phase;
  const sendQueued = conversation.sendQueued;
  const cancelConversation = conversation.cancel;
  const [pushTask, setPushTask] = useState<{ conversationId: string; taskId: string }>();

  // Keep up with messages sent from other tabs or clients.
  useLiveTranscript(conversation.refreshTranscript, {
    enabled: Boolean(conversationRef),
    isBusy: conversation.phase === "streaming",
  });

  /**
   * What to call this conversation when nobody has named it.
   *
   * Derived from the reader's first message, which is the only thing about a
   * conversation that says what it is *about* — and it is free here and nowhere
   * else. Titling a *list* of conversations this way would cost a `ListTasks` per
   * row, so a list falls back to the id; this page has the transcript in hand
   * because it is rendering it.
   *
   * Display only: it is not written back. A stored auto-title would be a name
   * nobody chose, indistinguishable from one somebody did, and the reader could
   * never tell whether clearing it would restore anything. The rename control on
   * the agent's page is where a name comes from.
   */
  const autoTitle = useMemo(() => {
    const firstFromReader = conversation.messages.find((message) => message.role === "user");
    return autoTitleFrom(firstFromReader && messageSummary(firstFromReader));
  }, [conversation.messages]);

  const [isSharing, setSharing] = useState(false);
  /** The snapshot sharing was opened from, when it was opened from one. */
  const [sharingCheckpoint, setSharingCheckpoint] = useState<Checkpoint>();
  /*
   * Whether the details dialog is open, read from the address (see
   * `CONVERSATION_DETAILS_PARAM`). Replaced rather than pushed, so opening and closing
   * it adds no Back steps.
   */
  const [searchParams, setSearchParams] = useSearchParams();
  const isShowingDetails = searchParams.has(CONVERSATION_DETAILS_PARAM);
  const setShowingDetails = useCallback(
    (show: boolean) =>
      setSearchParams(
        (params) => {
          if (show) params.set(CONVERSATION_DETAILS_PARAM, "");
          else params.delete(CONVERSATION_DETAILS_PARAM);
          return params;
        },
        { replace: true },
      ),
    [setSearchParams],
  );

  const invalidateConversations = useInvalidateConversations();
  const conversationUrl = useConversationUrl();
  const checkpoints = useCheckpoints(id);
  /**
   * Boundaries saved since this page loaded, by the message they were saved at.
   *
   * See `checkpointsByMessage`: the controller ties a checkpoint to a *turn*, and the
   * message the reader has just sent does not know its turn yet.
   */
  /*
   * Held against the conversation it belongs to, and read only for that one.
   *
   * The marks are keyed by message id, and a fork is given copies of its source's
   * messages under the same ids — so a fork opened from this page inherited marks for
   * boundaries it does not have. Carrying the conversation with them is what drops
   * them: a different `id` reads as no marks, with no effect to clear anything and no
   * render in between where the old ones still apply. The same shape `useConversation` gives
   * its transcript, and for the same reason. The controller's list is the truth; this
   * only ever covers the gap before the first read of it lands.
   */
  const [savedHere, setSavedHere] = useState<SavedMarks>(NO_MARKS);
  const marksHere = savedHere.conversation === id ? savedHere.marks : NO_MARKS.marks;
  const [isCheckpointing, setCheckpointing] = useState(false);
  /*
   * Which snapshot's details are open, as the record rather than as an id into the list.
   *
   * An id would make the modal's existence depend on a read that is refreshed under it:
   * a rename re-reads the boundaries, and a `find` over the list mid-refresh is a modal
   * that unmounts and takes the reader's half-typed name with it. A rename hands the
   * renamed record straight back here instead, so what is on screen never waits on a
   * list to agree with it.
   */
  const [openCheckpoint, setOpenCheckpoint] = useState<Checkpoint>();
  const openSnapshot = useCallback(
    (checkpointId: string) =>
      setOpenCheckpoint(checkpoints.data?.find((row) => row.id === checkpointId)),
    [checkpoints.data, setOpenCheckpoint],
  );
  /* The rename box, reachable from the line as well as from the record — held as its
     own record for the reason `openCheckpoint` is. */
  const [renamingCheckpoint, setRenamingCheckpoint] = useState<Checkpoint>();
  const renameSnapshot = useCallback(
    (checkpointId: string) =>
      setRenamingCheckpoint(checkpoints.data?.find((row) => row.id === checkpointId)),
    [checkpoints.data, setRenamingCheckpoint],
  );

  const shareSnapshot = useCallback(
    (checkpointId: string) => {
      const checkpoint = checkpoints.data?.find((row) => row.id === checkpointId);
      if (!checkpoint) return;
      setSharingCheckpoint(checkpoint);
      setSharing(true);
    },
    [checkpoints.data],
  );

  const checkpointByMessage = useMemo(
    () => checkpointsByMessage(conversation.messages, checkpoints.data, marksHere),
    [conversation.messages, checkpoints.data, marksHere],
  );
  /* The same list keyed by id, so a line can name itself without the transcript
     searching the list once per boundary it draws. */
  const checkpointsById = useMemo(
    () => new Map((checkpoints.data ?? []).map((saved) => [saved.id, saved])),
    [checkpoints.data],
  );
  /*
   * Whether there is a boundary to save.
   *
   * Something has to have been said, and the latest turn must not already be saved —
   * a second checkpoint at the same boundary is a second row that forks identically,
   * which is a way of filling the list rather than a thing anyone wants.
   */
  const latest = conversation.messages[conversation.messages.length - 1];
  const canCheckpoint = Boolean(latest?.taskId) && !checkpointByMessage.has(latest.id);

  /*
   * Saves the conversation's current turn boundary.
   *
   * Recorded against the reader's latest message as well as read back from the
   * controller, because the boundary has to show before the next read lands — see
   * `checkpointsByMessage` for why the message alone cannot say which turn it is in.
   */
  const saveSnapshot = useCallback(async (name?: string): Promise<Checkpoint> => {
    if (!id || !latest?.taskId) throw new Error("There is no finished turn to save.");
    const anchor = [...conversation.messages].reverse().find((m) => m.role === "user")?.id;
    let checkpoint = await apiClient.agentInstances.checkpoints.create(id, latest.taskId);
    if (name) {
      // Saving takes no name, so it is given one afterward. A snapshot that kept
      // its generated name is still the snapshot that was asked for.
      try {
        checkpoint = await apiClient.agentInstances.checkpoints.rename(checkpoint.id, name);
      } catch (cause: unknown) {
        console.error("Could not name the snapshot:", cause);
      }
    }
    if (anchor) {
      setSavedHere((current) => {
        const marks = new Map(current.conversation === id ? current.marks : []);
        marks.set(anchor, checkpoint.id);
        return { conversation: id, marks };
      });
    }
    // The snapshot is saved and its mark is drawn. A list that could not be read
    // again does not undo either, so it must not report the save as failed: a
    // caller told so would leave behind a snapshot it believes was never made.
    try {
      await checkpoints.refresh();
    } catch (cause: unknown) {
      console.error("Could not re-read the snapshots after saving one:", cause);
    }
    return checkpoint;
  }, [id, conversation.messages, checkpoints, latest]);

  const checkpointConversation = useCallback(async () => {
    if (!id || !latest?.taskId) return;
    setCheckpointing(true);
    try {
      await saveSnapshot();
      toast.success("Snapshot saved");
    } catch (cause: unknown) {
      const reason = cause instanceof Error ? cause.message : String(cause);
      console.error("Could not checkpoint the conversation:", cause);
      toast.error(`Could not save the snapshot: ${reason}`);
    } finally {
      setCheckpointing(false);
    }
  }, [id, latest, saveSnapshot]);

  /** Removes a snapshot this page saved, and the mark drawn for it. */
  const discardSnapshot = useCallback(
    async (checkpointId: string) => {
      await apiClient.agentInstances.checkpoints.remove(checkpointId);
      setSavedHere((current) => ({
        conversation: current.conversation,
        marks: new Map([...current.marks].filter(([, saved]) => saved !== checkpointId)),
      }));
      await checkpoints.refresh();
    },
    [checkpoints],
  );

  /*
   * Where a share link that lets people fork would fork from.
   *
   * Opened from a snapshot, it is that snapshot. Opened from the conversation, it
   * is the latest finished turn: the snapshot already there, or one saved when the
   * link is made, so a reader forks what the owner was looking at.
   */
  const latestCheckpointId = latest ? checkpointByMessage.get(latest.id) : undefined;
  const latestCheckpoint = latestCheckpointId ? checkpointsById.get(latestCheckpointId) : undefined;
  const isStreaming = conversation.phase === "streaming";
  const shareFork = useMemo((): ShareForkSource => {
    const known = { checkpoints: checkpoints.data ?? [] };
    if (sharingCheckpoint) return { ...known, checkpoint: sharingCheckpoint };
    if (isStreaming) {
      return { ...known, unavailable: "Wait for the agent to finish replying to let people fork a copy." };
    }
    if (!latest?.taskId) return known;
    // Whether the latest turn already has a snapshot is read from the list. Until
    // it has been read, saving one could make a second for the same turn.
    if (checkpoints.data === undefined) {
      return {
        ...known,
        unavailable: checkpoints.error
          ? "This conversation's snapshots could not be read. Reload to let people fork a copy."
          : "Loading this conversation's snapshots.",
      };
    }
    return {
      ...known,
      snapshotLatest: async () => {
        if (latestCheckpoint) return { checkpoint: latestCheckpoint };
        const checkpoint = await saveSnapshot(sharedSnapshotName(new Date()));
        return { checkpoint, discard: () => discardSnapshot(checkpoint.id) };
      },
    };
  }, [
    checkpoints.data,
    checkpoints.error,
    sharingCheckpoint,
    isStreaming,
    latest?.taskId,
    latestCheckpoint,
    saveSnapshot,
    discardSnapshot,
  ]);

  /*
   * Removes a saved boundary.
   *
   * The mark this page holds for it goes too: `savedHere` is what draws the line for
   * a boundary saved since the page loaded, so leaving it would keep the line on
   * screen over a checkpoint the controller no longer has.
   */
  const deleteCheckpoint = useCallback(
    async (checkpointId: string) => {
      try {
        await apiClient.agentInstances.checkpoints.remove(checkpointId);
        setSavedHere((current) => ({
          conversation: current.conversation,
          marks: new Map([...current.marks].filter(([, saved]) => saved !== checkpointId)),
        }));
        toast.success("Snapshot deleted");
      } catch (cause: unknown) {
        const reason = cause instanceof Error ? cause.message : String(cause);
        console.error("Could not delete the checkpoint:", cause);
        toast.error(`Could not delete: ${reason}`);
        return;
      }
      try {
        await checkpoints.refresh();
      } catch (cause: unknown) {
        console.error("Could not re-read the saved boundaries:", cause);
      }
    },
    [checkpoints],
  );

  /*
   * A new conversation holding the transcript up to a saved boundary, which is then
   * opened. Forking the same boundary again is allowed and makes another one.
   */
  const forkCheckpoint = useCallback(
    async (checkpointId: string) => {
      try {
        // No name passed: `ForkAgentInstance` titles the fork after the snapshot's
        // own name, so sending one here would be a second rename overwriting it.
        const forked = await apiClient.agentInstances.checkpoints.fork(checkpointId);
        await invalidateConversations();
        // Named for what was made, not what it came from: the fork carries the
        // snapshot's name, so naming the source here reports the wrong conversation.
        toast.success(forked.name ? `Forked into “${forked.name}”` : "Forked the conversation");
        navigate(conversationUrl({ id: forked.id }));
      } catch (cause: unknown) {
        const reason = cause instanceof Error ? cause.message : String(cause);
        console.error("Could not fork conversation:", cause);
        toast.error(`Could not fork: ${reason}`);
      }
    },
    [conversationUrl, invalidateConversations, navigate],
  );

  /**
   * Starts another conversation with this agent.
   *
   * A new instance of the same Agent — which is what a second conversation *is* — so
   * this needs the current instance loaded to copy the Agent reference from. The rail's button
   * is disabled until then rather than creating something from a half-read record.
   */

  // Automatic runtime quiescence leaves the conversation ready for its next turn.
  const state = instance.data?.state;
  const canSend = state === "ready";

  /*
   * Watching the instance while it is doing something.
   *
   * The lifecycle indicator reads `AgentInstance.operation`, which the controller
   * claims and clears as it works — so it only ever *changes* on a re-read, and a
   * page that read the record once at mount would show whichever operation was in
   * flight when it loaded, forever. So it is re-read while there is something to
   * see and left alone when there is not: a conversation page open on an idle agent makes
   * no requests at all.
   *
   * Driven from a timer calling `refresh()` rather than from SWR's
   * `refreshInterval`, for the reason recorded against the substrate page: SWR
   * deduplicates a revalidation for `dedupingInterval` ms *after the response*, so
   * a short interval quietly becomes a long one and the page reports a poll rate
   * it is not keeping. And a tick that would overlap the one still in flight is
   * dropped rather than queued, because a slow read must not build a backlog.
   */
  const isAwaitingReply = Boolean(conversation.pendingQuestion);

  /** The message box, so the caret can be handed back to it after a question. */
  const composerRef = useRef<ConversationComposerHandle>(null);
  // Counts composer sends, so the transcript jumps to its foot on each one.
  const [sentCount, setSentCount] = useState(0);
  const queuedByConversation = useSyncExternalStore(queuedMessageStore.subscribe, () => queuedMessageStore.queues);
  const activeConversationIdRef = useRef(id);
  const mountedRef = useRef(false);
  const drainingConversationsRef = useRef(new Set<string>());
  const activeQueuedSendsRef = useRef(new Map<string, {
    conversationId: string;
    message: QueuedMessage;
    accepted: boolean;
    stopped: boolean;
  }>());
  const [drainRevision, setDrainRevision] = useState(0);
  const queueForConversation = id ? queuedByConversation.get(id) ?? EMPTY_QUEUE : EMPTY_QUEUE;
  const sentMessages = useMemo(() => sentHistory(conversation.messages), [conversation.messages]);
  const [queueHeight, setQueueHeight] = useState(0);

  useLayoutEffect(() => {
    activeConversationIdRef.current = id;
  }, [id]);

  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);

  const updateQueueFor = queuedMessageStore.update;

  const updateQueue = useCallback((update: (current: QueuedMessage[]) => QueuedMessage[]) => {
    if (!id || activeConversationIdRef.current !== id) return;
    updateQueueFor(id, update);
  }, [id, updateQueueFor]);

  const enqueueMessage = useCallback((text: string, files: File[]) => {
    if (!id || activeConversationIdRef.current !== id || (!text.trim() && !files.length)) return false;
    updateQueue((current) => [...current, { id: randomId(), text, files: [...files] }]);
    return true;
  }, [id, updateQueue]);

  const restoreQueuedMessages = useCallback(() => {
    const messages = id ? queuedMessageStore.queues.get(id) ?? EMPTY_QUEUE : EMPTY_QUEUE;
    if (!messages.length) return undefined;
    const text = messages.map(({ text }) => text).join("\n");
    const files = messages.flatMap(({ files }) => files);
    updateQueue(() => []);
    return { text, files };
  }, [id, updateQueue]);

  // A message and every one queued after it come back together, in queue order, so nothing is left to send ahead of them.
  const restoreQueuedMessage = useCallback((messageId: string) => {
    const queued = id ? queuedMessageStore.queues.get(id) ?? EMPTY_QUEUE : EMPTY_QUEUE;
    const index = queued.findIndex((item) => item.id === messageId);
    if (index < 0) return;
    const restored = queued.slice(index);
    composerRef.current?.restore(restored.map(({ text }) => text).join("\n"), restored.flatMap(({ files }) => files));
    updateQueue((items) => items.filter((item) => !restored.includes(item)));
  }, [id, updateQueue]);

  const cancelTurn = useCallback(async () => {
    if (id) {
      const current = queuedMessageStore.queues.get(id) ?? [];
      const active = activeQueuedSendsRef.current.get(id);
      if (active && !active.accepted) active.stopped = true;
      if (current.length) {
        composerRef.current?.restore(
          current.map(({ text }) => text).join("\n"),
          [...current.flatMap(({ files }) => files)],
        );
      }
      updateQueue(() => []);
    }
    await cancelConversation();
  }, [cancelConversation, id, updateQueue]);

  // Per conversation: the queued head whose refusal is the failed turn on screen, so Retry resends it from the queue.
  const [refusedHeads, setRefusedHeads] = useState<ReadonlyMap<string, string>>(() => new Map());
  if (id && conversation.turnPhase !== "failed" && refusedHeads.has(id)) setRefusedHeads(forgetRefusedHead(id));

  // Stopped heads refused after the reader left, handed to the composer when they return.
  const pendingRestoresRef = useRef(queuedMessageStore.pendingRestores);
  useEffect(() => {
    const pending = id ? pendingRestoresRef.current.get(id) : undefined;
    if (!id || !pending || !composerRef.current) return;
    pendingRestoresRef.current.delete(id);
    composerRef.current.restore(pending.text, pending.files);
  }, [id]);

  const sendQueuedHead = useCallback((conversationId: string, head: QueuedMessage) => {
    drainingConversationsRef.current.add(conversationId);
    updateQueueFor(conversationId, (current) => current[0]?.id === head.id ? current.slice(1) : current);
    const active = { conversationId, message: head, accepted: false, stopped: false };
    activeQueuedSendsRef.current.set(conversationId, active);
    // Unaccepted: a stopped head goes to that conversation's composer (now or on return), any other back to the front.
    // Also after the page unmounted (its send is aborted then), so the store keeps it.
    const returnRefusedHead = () => {
      if (active.accepted) return;
      if (active.stopped) {
        if (mountedRef.current && activeConversationIdRef.current === conversationId && composerRef.current) composerRef.current.restore(head.text, head.files);
        else pendingRestoresRef.current.set(conversationId, head);
        return;
      }
      updateQueueFor(conversationId, (current) => [head, ...current]);
      setRefusedHeads((current) => new Map(current).set(conversationId, head.id));
    };
    void (async () => {
      try {
        const accepted = await sendQueued(head.text, head.files, () => { active.accepted = true; }, head.id);
        if (!accepted) returnRefusedHead();
      } catch {
        returnRefusedHead();
      } finally {
        if (activeQueuedSendsRef.current.get(conversationId) === active) activeQueuedSendsRef.current.delete(conversationId);
        drainingConversationsRef.current.delete(conversationId);
        if (mountedRef.current && activeConversationIdRef.current === conversationId) setDrainRevision((current) => current + 1);
      }
    })();
  }, [sendQueued, updateQueueFor]);

  useEffect(() => {
    if (
      !id || !conversationRef || conversation.isLoadingHistory || !canSend || conversationPhase !== "idle" ||
      isAwaitingReply || conversation.turnPhase === "failed" || !queueForConversation.length ||
      drainingConversationsRef.current.has(id)
    ) return;
    const head = queueForConversation[0];
    if (queuedMessageStore.queues.get(id)?.[0]?.id !== head.id) return;
    sendQueuedHead(id, head);
  }, [id, conversationRef, conversation.isLoadingHistory, canSend, conversationPhase, isAwaitingReply, conversation.turnPhase, sendQueuedHead, queueForConversation, drainRevision]);

  // Retry of a refused queued head resends it from the queue under its id. One the reader deleted or
  // took back is not resent: the action reads Dismiss and only clears the failure.
  const conversationRetry = conversation.retry;
  const dismissFailure = conversation.dismissFailure;
  const refusedHead = id ? refusedHeads.get(id) : undefined;
  const failureDismisses = (refusedHead !== undefined && queueForConversation[0]?.id !== refusedHead) || Boolean(conversation.retryDismisses);
  const retryTurn = useCallback(async () => {
    if (!id || refusedHead === undefined || drainingConversationsRef.current.has(id)) {
      await conversationRetry();
      return;
    }
    setRefusedHeads(forgetRefusedHead(id));
    const head = queuedMessageStore.queues.get(id)?.[0];
    if (head?.id === refusedHead) sendQueuedHead(id, head);
    else dismissFailure();
  }, [conversationRetry, dismissFailure, id, refusedHead, sendQueuedHead]);
  const transcriptConversation = { ...conversation, retry: retryTurn };

  // A refused head at the queue front goes first: a composer send queues behind it.
  const conversationSend = conversation.send;
  const sendFromComposer = useCallback(async (text: string, files: File[]) => {
    if (refusedHead !== undefined && queueForConversation[0]?.id === refusedHead) {
      enqueueMessage(text, files);
      return;
    }
    setSentCount((count) => count + 1);
    await conversationSend(text, files);
  }, [conversationSend, enqueueMessage, queueForConversation, refusedHead]);

  /*
   * Opening a conversation puts the caret in its box.
   *
   * Not `autoFocus` on the composer, which fires once when it mounts — and it mounts
   * disabled, because `canSend` is read from an instance that has not been fetched
   * yet. A focus that happens before the box can be typed in is a focus that does not
   * happen at all, so this waits for the state that enables it.
   *
   * Once per conversation, tracked rather than left to fire whenever `canSend` is
   * true. A conversation that finishes preparing flips it mid-visit, and the
   * caret is by then wherever the reader put it — quite possibly in the field
   * answering a question, which is the one place taking it from would cost them
   * typing.
   */
  const focusedFor = useRef<string>(undefined);
  useEffect(() => {
    if (!id || !canSend || focusedFor.current === id) return;
    focusedFor.current = id;
    composerRef.current?.focus();
  }, [id, canSend]);

  /*
   * The message this conversation was created for, sent once on arrival.
   *
   * `AgentNewConversationPage` creates the instance from the first message and hands the text
   * over rather than sending it itself — there is no transcript on that page to put
   * the answer in. Sending it here means the reader sees their own words in the
   * conversation they are going to keep reading.
   *
   * Taken from the handoff on mount, so Back, forward and reload never find it again.
   * Sending a message twice is not a cosmetic fault — it is two turns, and the second
   * is refused while the first is in flight.
   */
  const firstMessage = useRef<FirstMessage | undefined>(undefined);
  // Shown as sent from the first frame, as any send is; the history read before sending has nothing to show.
  const [arrivedWith, setArrivedWith] = useState(() => {
    const message = id ? peekFirstMessage(id) : undefined;
    return { id, message: message && startingMessageFor(message) };
  });
  // Dropped on leaving, so coming back reads the history rather than showing it as sent again.
  if (arrivedWith.message && arrivedWith.id !== id) setArrivedWith({ id, message: undefined });
  const startingMessage =
    arrivedWith.id === id && !conversation.messages.length && !conversation.turnError && !conversation.historyError && !instance.error
      ? arrivedWith.message
      : undefined;
  useEffect(() => {
    if (!id) return;
    firstMessage.current ??= takeFirstMessage(id);
    return () => {
      // Handed back for a remount on this address; dropped once the reader has left.
      if (firstMessage.current && window.location.pathname === here) {
        handOffFirstMessage(id, firstMessage.current);
      }
      firstMessage.current = undefined;
    };
    // `here` follows `id`, and reading a newer one would hand the message to the wrong page.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);
  useEffect(() => {
    const message = firstMessage.current;
    /*
     * Held until the transcript has been read, which is not merely tidy.
     *
     * The history read owns the same abort controller the send does, and its cleanup
     * aborts whatever is in flight. Sending during mount — while that read is still
     * open, and while React is double-invoking effects in development — put the
     * reader's message on screen and then killed the request before it reached the
     * wire: a conversation showing what you typed, never answering, and no
     * `SendStreamingMessage` in the controller's log at all.
     */
    if (!message || !conversationRef || conversation.isLoadingHistory) return;
    // This can run after the reader has left but before the page unmounts. The send
    // would be aborted, so the message is left for the cleanup above to drop.
    if (window.location.pathname !== here) return;
    firstMessage.current = undefined;
    void conversation.send(message.text, message.files);
    // Keyed on the conversation id, not on the `conversation` controller: it is rebuilt every render
    // and depending on it would re-run this on each one.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id, conversation.isLoadingHistory]);
  const isBusy = isLifecycleBusy(instance.data, conversation.turnPhase, isAwaitingReply);

  /*
   * The conversation list is deliberately not re-read when this one's state changes.
   *
   * The rail draws the open conversation from the live read above, so its indicator is
   * already current and nothing here is stale to a reader. Refreshing the list to make
   * the other readers of it agree sooner looked harmless and silently broke sending:
   * the re-render reaches `useConversation`, whose history effect aborts the controller an
   * in-flight send is using, so the message went nowhere and nothing said so. Gating it
   * on an idle turn was not enough either, because the state moves once during the
   * resume that happens *before* the turn starts.
   *
   * That is a fragility in `useConversation` — one effect owning another's abort — and worth
   * fixing there rather than worked around here. Until then the list catches up on its
   * next ordinary read, which costs nothing a reader can see.
   */

  // Held in a ref so the interval is not torn down and rebuilt every time SWR
  // hands back a new function identity — which would reset the clock on each read.
  const refreshInstance = useRef(instance.refresh);
  useEffect(() => {
    refreshInstance.current = instance.refresh;
  });

  /*
   * Reverts the runtime on the reader's request.
   *
   * Offered while a recovery is pending, since a failed one stays FAILED/REVERT until
   * something retries it, and when sends keep being refused, since a crashed runtime
   * looks READY until something observes it. Either way it is explicit, so it works
   * whether or not the controller recovers on send. A healthy runtime is returned
   * unchanged, and one that cannot be recovered is recorded as lost.
   */
  const [isRecovering, setRecovering] = useState(false);
  const recover = useCallback(async () => {
    if (!id) return;
    setRecovering(true);
    try {
      const recovered = await apiClient.agentInstances.revert(id);
      toast.success(recovered.state === "ready"
        ? "The runtime is ready. Retry your message."
        : "Recovery finished.");
    } catch (cause: unknown) {
      console.error("Could not recover the conversation:", cause);
      toast.error(cause instanceof ApiError && cause.code === "Aborted"
        ? "The runtime is busy with another operation. Try again shortly."
        : `Could not recover: ${cause instanceof Error ? cause.message : String(cause)}`);
    } finally {
      setRecovering(false);
      await refreshInstance.current().catch((cause: unknown) => {
        console.error("Could not re-read the conversation:", cause);
      });
    }
  }, [id]);

  useEffect(() => {
    if (!isBusy) return;
    let inFlight = false;
    const timer = setInterval(() => {
      if (inFlight) return;
      inFlight = true;
      void refreshInstance.current().finally(() => {
        inFlight = false;
      });
    }, LIFECYCLE_POLL_MS);
    return () => clearInterval(timer);
  }, [isBusy]);

  /*
   * And once more when the agent goes quiet.
   *
   * The last poll before a turn ends can land while the controller is still
   * claiming an operation, so without this the indicator would keep the previous
   * reading until the reader did something else. Fired on the *transition* out of
   * busy rather than on every render, so an idle page still makes no requests.
   */
  const wasBusy = useRef(isBusy);
  useEffect(() => {
    if (wasBusy.current && !isBusy) void refreshInstance.current();
    wasBusy.current = isBusy;
  }, [isBusy]);

  return (
    // One tool lookup for the whole conversation, so tool cards stay cheap however many there are.
    <DiscoveredToolsProvider value={discoveredTools}>
    <div data-testid="agent-surface">
      <div css={{
          display: "flex",
          // The columns are a rail, two one-icon gutters and the conversation between
          // them. At `space(6)` the gutters sat in more air than they are wide, which
          // read as three separated panels rather than one page.
          ...agentSurfaceRow,
          ...agentSurfaceToFoot(theme.layout.headerHeight),
          /*
           * `flex-start`, not `stretch`.
           *
           * Stretched, each sidebar is as tall as the whole conversation — and a sticky
           * element as tall as its scroll container has nowhere to stick, so on a long
           * conversation both rails scrolled away with the page. At `flex-start` they keep
           * their own height and stay put, which is the entire reason they are sticky.
           */
          alignItems: "flex-start",
        }}>
        {id ? (
          <AgentRail
            instanceRef={{ id }}
            instance={instance.data}
            instances={instances}
            autoTitle={autoTitle}
            // Only this page needs to know: deleting the conversation it is showing
            // leaves it on an address that no longer resolves.
            onDeleted={(target) => {
              if (target.id === id) navigate(paths.agents);
            }}
            onShare={conversationRef ? () => setSharing(true) : undefined}
            /* In the rail's gutter, under the collapse toggle, rather than in a row of
               its own across the conversation. It is one icon; a whole row for it cost
               the transcript its width and left the three controls at the top of the
               page on different lines as soon as anything scrolled. */
            gutterActions={
              conversationRef ? (
                <>
                <Tooltip title="Share this conversation" placement="right">
                  <Button
                    type="text"
                    size="small"
                    icon={<Share2 size={16} aria-hidden />}
                    onClick={() => setSharing(true)}
                    aria-label="Share this conversation"
                    data-testid="conversation-share"
                    css={iconControlStyles(theme)}
                  />
                </Tooltip>
                {/* Under Share, in the same gutter. It was an entry in the rail, which
                    meant leaving the conversation to read four facts about it and then
                    finding the way back — reference that costs a navigation is
                    reference nobody consults. */}
                <Tooltip title="Conversation details" placement="right">
                  <Button
                    type="text"
                    size="small"
                    icon={<FileText size={16} aria-hidden />}
                    onClick={() => setShowingDetails(true)}
                    aria-label="Conversation details"
                    data-testid="conversation-details"
                    css={iconControlStyles(theme)}
                  />
                </Tooltip>
                </>
              ) : null
            }
          />
        ) : null}

        <section
          data-testid="conversation-panel"
          css={{
            flex: 1,
            minWidth: 0,
            /*
             * A column, not a three-row grid.
             *
             * It was `grid-template-rows: auto 1fr auto`, which assumes exactly three
             * children — and this panel has a varying number of them, because the
             * notices above the transcript come and go with the conversation's state.
             * A fourth child pushed the `1fr` onto a different row, so the transcript
             * stopped being the part that grows and the composer moved: the flicker a
             * reader saw when clicking between conversations, worst on the short ones
             * where the composer is not pinned to the foot of the viewport anyway.
             *
             * As a column the transcript is the only thing that grows, whatever else
             * is on screen, so the composer stays where it is.
             */
            display: "flex",
            flexDirection: "column",
            /* Small, because the biggest gap in this column is the one between the last
               thing the agent said and the box you reply in — and the two are a
               conversation, not two separate parts of a page. The composer paints its
               own fade above itself, which is the separation that was wanted. */
            gap: theme.space(2),
            // Fixed to the space under the header; only the transcript scrolls, so the message box never moves.
            ...agentSurfaceMain(theme.layout.headerHeight),
          }}
        >
          {/* The panel's own controls. What the agent is doing sits at the leading
              edge, where a reader's eye already is for the conversation below it;
              sharing is a capability of one conversation, so it is offered at the
              corner the panel opens from. */}

          {instance.error ? (
            <Alert
              type="error"
              showIcon
              data-testid="conversation-instance-error"
              title="Could not load this conversation"
              description={
                instance.error.code === "NotFound"
                  ? /*
                     * `NotFound` here does not mean "gone".
                     *
                     * `GetAgentInstance` resolves through `GetAgentInstanceForUser`
                     * with the caller's id in the WHERE clause, so somebody else's
                     * conversation answers not-found rather than refused — the two
                     * are indistinguishable on the wire, by design. Reporting only
                     * the controller's wording would tell a reader their
                     * conversation had been deleted when it is simply not theirs.
                     */
                    `${instance.error.message} It may also belong to someone else: a conversation is scoped to whoever created it, and one you cannot read is reported the same way as one that does not exist.`
                  : instance.error.message
              }
            />
          ) : null}

          {instance.data && !canSend ? (
            <Alert
              type="warning"
              showIcon
              data-testid="conversation-not-ready"
              {...notReadyCopy(instance.data, (checkpoints.data ?? []).some(canForkFrom))}
              action={instance.data.operation === "revert" ? (
                <Button size="small" loading={isRecovering} onClick={() => void recover()}>
                  Recover
                </Button>
              ) : undefined}
            />
          ) : null}

          {/* The transcript owns its own scrolling now, so this passes it the room to
              do it in and nothing else. */}
          <ConversationTranscript
            conversation={transcriptConversation}
            retryLabel={failureDismisses ? "Dismiss" : undefined}
            // The queue floats over the transcript's foot.
            footInset={queueHeight}
            isLoading={instance.isLoading}
            startingMessage={startingMessage}
            conversationId={id}
            onOpenCheckpoint={openSnapshot}
            onRenameCheckpoint={renameSnapshot}
            onFork={forkCheckpoint}
            onShareCheckpoint={shareSnapshot}
            onDeleteCheckpoint={deleteCheckpoint}
            // A conversation that is not ready has its own alert with Recover.
            onRecover={canSend ? () => void recover() : undefined}
            // At the bottom, the next thing to do is reply.
            onScrolledToLatest={() => composerRef.current?.focus()}
            isRecovering={isRecovering}
            // The mock conversation client has no A2A push store; hide the control rather
            // than showing a backend error over an otherwise scripted transcript.
            onManageTaskPush={isMockMode ? undefined : (taskId) => {
              if (conversationRef) setPushTask({ conversationId: conversationRef.id, taskId });
            }}
            checkpointsById={checkpointsById}
            checkpointByMessage={checkpointByMessage}
            sentCount={sentCount}
            // The question is answered in a field inside the transcript, and once it
            // has been, the next thing typed is an ordinary message. The transcript
            // has no business knowing the composer exists, so the page it belongs to
            // hands the caret back.
            onAnswered={() => composerRef.current?.focus()}
          />

          {/* Stuck to the foot of the viewport rather than the foot of the page. The
              page is what scrolls, so a composer in normal flow would be below the
              fold for the whole of a long conversation — the one control the reader
              always needs, permanently out of reach. The fade above it is so text
              does not appear to end abruptly at its top edge. */}
          <div
            css={{
              position: "sticky",
              bottom: 0,
              flexShrink: 0,
              paddingBlockEnd: theme.space(4),
              // Cancels the panel gap: the transcript's own 16px is the space above the box, matching the 16px below.
              marginBlockStart: `calc(-1 * ${theme.space(2)})`,
              background: `linear-gradient(to bottom, transparent, ${theme.color.bg} ${theme.space(4)})`,
              display: "grid",
              // Tight: the status line belongs to the box above it and reads as its
              // state rather than as a separate thing under it.
              gap: theme.space(1),
            }}
          >
            <QueuedMessages
              // Keyed so switching conversations swaps the block instead of easing the old one shut.
              key={id}
              messages={queueForConversation}
              onDelete={(messageId) => updateQueue((items) => items.filter((item) => item.id !== messageId))}
              onRestore={restoreQueuedMessage}
              onEmptied={() => composerRef.current?.focus()}
              onHeight={setQueueHeight}
            />
            <ConversationComposer
              ref={composerRef}
              send={sendFromComposer}
              isStreaming={conversation.phase === "streaming"}
              onCancel={cancelTurn}
              enqueue={enqueueMessage}
              onRestoreQueuedMessages={restoreQueuedMessages}
              history={sentMessages}
              canAttach={canAttach}
              runtime={runtime}
              loading={canAttach === undefined && !instance.error}
              key={id}
              onCheckpoint={checkpointConversation}
              canCheckpoint={canCheckpoint}
              isCheckpointing={isCheckpointing}
              // Disabled rather than hidden: a missing composer reads as a rendering
              // fault, where a disabled one with the state named above it explains
              // itself. A conversation holding a question keeps its composer, because
              // the box is how the question is answered — the answer names the parked
              // turn and resumes it.
              // Not while the first message is starting: it reads as sent, like any other send.
              disabled={!canSend && !startingMessage}
              holdSend={Boolean(startingMessage)}
              autoFocus={Boolean(arrivedWith.message)}
            />

          </div>
        </section>

        {/* What the agent is, beside what it said. Its contents wait for the instance read; the column does not. */}
        <AgentContextAside ready={Boolean(instance.data ?? listedAgent)} unavailable={Boolean(instance.error)}>
          {instance.data ? (
            <AgentContextPanel
              instance={instance.data}
              autoTitle={autoTitle}
              onShowDetails={() => setShowingDetails(true)}
              onShare={conversationRef ? () => setSharing(true) : undefined}
            />
          ) : listedAgent ? (
            <AgentContextPanel
              agentRef={{ namespace: listedAgent.split("/")[0], name: bareName(listedAgent) }}
              conversationPending
            />
          ) : null}
        </AgentContextAside>
      </div>

      <ConversationDetailsModal
        instance={instance}
        autoTitle={autoTitle}
        open={isShowingDetails}
        onClose={() => setShowingDetails(false)}
      />

      {conversationRef && pushTask?.conversationId === conversationRef.id ? (
        <TaskPushNotificationsModal
          key={`${conversationRef.id}/${pushTask.taskId}`}
          conversation={conversationRef}
          taskId={pushTask.taskId}
          onClose={() => setPushTask(undefined)}
        />
      ) : null}

      {/* Mounted only while a snapshot is open, so the rename box inside it seeds from
          the record rather than from whichever snapshot was opened first. */}
      {openCheckpoint && id ? (
        <SnapshotDetailsModal
          checkpoint={openCheckpoint}
          instanceId={id}
          onClose={() => setOpenCheckpoint(undefined)}
          onFork={forkCheckpoint}
          onDelete={deleteCheckpoint}
          onRenamed={(renamed) => {
            setOpenCheckpoint(renamed);
            // The line on the transcript and anything else reading the list, which
            // this modal no longer waits on.
            return checkpoints.refresh();
          }}
        />
      ) : null}

      {/* Mounted only while open, so the box seeds from the record it is for. */}
      {renamingCheckpoint ? (
        <SnapshotRenameDialog
          checkpoint={renamingCheckpoint}
          onClose={() => setRenamingCheckpoint(undefined)}
          onRenamed={() => {
            setRenamingCheckpoint(undefined);
            // The line on the transcript reads the list, so it is the list that has to
            // hear about the new name.
            return checkpoints.refresh();
          }}
        />
      ) : null}

      {conversationRef ? (
        <ShareDialog
          // Remounted per source, so the fork switch starts on for a snapshot's
          // own Share action and off otherwise.
          key={sharingCheckpoint?.id ?? "conversation"}
          conversation={conversationRef}
          fork={shareFork}
          open={isSharing}
          onClose={() => {
            setSharing(false);
            setSharingCheckpoint(undefined);
          }}
        />
      ) : null}
    </div>
    </DiscoveredToolsProvider>
  );
}
