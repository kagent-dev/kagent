import { describe, expect, it } from "vitest";
import { softWrap } from "./softWrap";

describe("softWrap", () => {
  it("joins single newlines and keeps paragraph breaks", () => {
    expect(softWrap("You audit spend. Compare\nrequested CPU.\n\nReport the top ten.")).toBe(
      "You audit spend. Compare requested CPU.\n\nReport the top ten.",
    );
  });

  it("keeps list items, headings and fenced code on their own lines", () => {
    const text = "# Rules\nDo this:\n- one\n- two\n1. three\n```\na\nb\n```\nafter";
    expect(softWrap(text)).toBe(text);
  });

  it("keeps indented code, setext underlines and rules on their own lines", () => {
    const text = "Run this:\n    make build\n\tmake test\nTitle\n=====\nabove\n---\nbelow\n***\nend";
    expect(softWrap(text)).toBe(text);
  });

  it("keeps hard line breaks and their trailing spaces", () => {
    expect(softWrap("first  \nsecond\\\nthird\nfourth")).toBe("first  \nsecond\\\nthird fourth");
  });

  it("normalises CRLF", () => {
    expect(softWrap("a\r\nb")).toBe("a b");
  });
});
