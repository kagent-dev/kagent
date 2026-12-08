// A line that starts its own block: a list item, heading, quote, table row, or code fence.
const BLOCK_START = /^\s*([-*+]\s|\d+[.)]\s|#|>|\||```|~~~)/;
const FENCE = /^\s*(```|~~~)/;
// A line that nothing joins onto: a heading, table row, or code fence.
const BLOCK_WHOLE = /^\s*(#|\||```|~~~)/;

/**
 * `text` with single newlines inside a paragraph joined by a space, as markdown reads them.
 * Blank-line paragraph breaks, list items, headings and fenced code keep their lines.
 */
export function softWrap(text: string): string {
  const lines = text.replace(/\r\n?/g, "\n").split("\n");
  let out = "";
  let inFence = false;
  lines.forEach((line, index) => {
    const previous = lines[index - 1];
    const joins =
      index > 0 &&
      !inFence &&
      !BLOCK_WHOLE.test(previous) &&
      previous.trim() !== "" &&
      line.trim() !== "" &&
      !BLOCK_START.test(line);
    if (index === 0) out = line;
    else if (joins) out = `${out.trimEnd()} ${line.trimStart()}`;
    else out += `\n${line}`;
    if (FENCE.test(line)) inFence = !inFence;
  });
  return out;
}
