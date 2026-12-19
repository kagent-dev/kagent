// A line that starts its own block: a list item, heading, quote, table row, or code fence.
const BLOCK_START = /^\s*([-*+]\s|\d+[.)]\s|#|>|\||```|~~~)/;
const FENCE = /^\s*(```|~~~)/;
// A line that nothing joins onto: a heading, table row, code fence, or hard line break.
const BLOCK_WHOLE = /^\s*(#|\||```|~~~)|( {2}|\\)$/;
// A line that keeps its own line both ways: indented code, a setext underline or a rule.
const OWN_LINE = /^( {4}|\t)|^\s*(=+|-+|(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})\s*$/;

/**
 * `text` with single newlines inside a paragraph joined by a space, as markdown reads them.
 * Blank-line paragraph breaks, hard breaks, list items, headings, rules and code keep their lines.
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
      !OWN_LINE.test(previous) &&
      !OWN_LINE.test(line) &&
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
