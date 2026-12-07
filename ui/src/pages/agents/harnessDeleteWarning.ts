/** The delete confirmation for a harness; `count` is left out when the Agents using it could not be read. */
export function harnessDeleteWarning(count: number | undefined): string {
  if (count === undefined) {
    return "Could not determine every Agent using this Harness. Existing revisions are retained; Agents using it cannot prepare updated configuration.";
  }
  return `${count} Agent(s) directly reference this Harness. They cannot prepare updated configuration until it is restored or replaced. Their last successful revisions and existing conversations are retained.`;
}
