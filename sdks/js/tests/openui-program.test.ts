import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { mergeOpenUIStatements, validateOpenUIProgram } from "../src/index.js";
import { splitOpenUIStatements } from "../src/openui-program.js";

describe("an OpenUI program as text", () => {
  it("splits statements a bracket or a string carries across lines, without comments", () => {
    const program = 'root = Stack([a, b])\n// a note\na = Text("one\n(two")\nb = Card(\n  [c]\n)\nc = Tex';
    assert.deepEqual(splitOpenUIStatements(program), ["root = Stack([a, b])", 'a = Text("one\n(two")', "b = Card(\n  [c]\n)", "c = Tex"]);
    assert.deepEqual(splitOpenUIStatements(program, "finished"), ["root = Stack([a, b])", 'a = Text("one\n(two")', "b = Card(\n  [c]\n)"]);
    assert.deepEqual(splitOpenUIStatements("root = Stack([a\nb = 1", "closed"), []);
  });

  it("tells what is wrong with a program's brackets and statements", () => {
    assert.deepEqual(validateOpenUIProgram('root = Text("hi")'), []);
    assert.deepEqual(validateOpenUIProgram("root = Text(1))"), ["unmatched closing bracket"]);
    assert.deepEqual(validateOpenUIProgram("root = Stack([a"), ["unclosed string or bracket"]);
    assert.deepEqual(validateOpenUIProgram('root = Text("hi'), ["unclosed string or bracket"]);
    assert.deepEqual(validateOpenUIProgram("Text(1)"), ['invalid statement "Text(1)"']);
  });

  it("merges a patch onto a program, root first, removing what it nulls", () => {
    assert.equal(
      mergeOpenUIStatements('root = Stack([a])\na = Text("one")\nb = Text("two")', 'a = Text("1")\nb = null\nc = Text("3")'),
      'root = Stack([a])\na = Text("1")\nc = Text("3")',
    );
  });
});
