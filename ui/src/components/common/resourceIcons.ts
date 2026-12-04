import { Bot, Cable, CalendarClock, Cpu, GlobeLock, LayoutTemplate, MessageSquareText, Server, type LucideIcon } from "lucide-react";

/** One icon per resource kind, shared by the nav, resource links and details pages. */
export const resourceIcons = {
  agent: Bot,
  model: Cpu,
  mcpServer: Server,
  template: LayoutTemplate,
  harness: Cable,
  egressPolicy: GlobeLock,
  prompt: MessageSquareText,
  schedule: CalendarClock,
} satisfies Record<string, LucideIcon>;
