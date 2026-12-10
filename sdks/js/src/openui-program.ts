// OpenUI programs as text: their statements, the assignments they make, and a patch merged onto
// a program. Shared by what shows a turn's UI and what checks a catalog's examples.

const OPENUI_IDENT = /^\$?[A-Za-z_][A-Za-z0-9_]*$/;

/**
 * Merges an OpenUI statement patch onto an earlier OpenUI program: matching identifiers
 * update in place so `root` stays at the top, component identifiers assigned `null` are
 * removed, and new identifiers append at the end.
 */
export function mergeOpenUIStatements(base: string, patch: string): string {
  if (!base.trim()) {
    return patch;
  }
  if (!patch.trim()) {
    return base;
  }
  const order: string[] = [];
  const byIdent = new Map<string, string>();

  for (const raw of splitOpenUIStatements(base)) {
    const parsed = parseOpenUIAssignment(raw);
    if (!parsed) {
      continue;
    }
    if (!byIdent.has(parsed.ident)) {
      order.push(parsed.ident);
    }
    byIdent.set(parsed.ident, raw);
  }

  for (const raw of splitOpenUIStatements(patch)) {
    const parsed = parseOpenUIAssignment(raw);
    if (!parsed) {
      continue;
    }
    if (parsed.rhs === "null" && !parsed.ident.startsWith("$")) {
      byIdent.delete(parsed.ident);
      const idx = order.indexOf(parsed.ident);
      if (idx >= 0) {
        order.splice(idx, 1);
      }
      continue;
    }
    if (!byIdent.has(parsed.ident)) {
      order.push(parsed.ident);
    }
    byIdent.set(parsed.ident, `${parsed.ident} = ${parsed.rhs}`);
  }

  return order.flatMap((ident) => {
    const stmt = byIdent.get(ident);
    return stmt !== undefined ? [stmt] : [];
  }).join("\n");
}

/**
 * Which statements of an OpenUI program count: `all` of them; those `closed`, leaving out one a
 * bracket or a string left open; or those `finished`, also leaving out the line no newline has
 * ended, which is still being written.
 */
export type OpenUIKeep = "all" | "closed" | "finished";

/** A program's statements, and whether a bracket closed that none opened or one, or a string, stayed open. */
export type OpenUIScan = {
  readonly statements: string[];
  readonly unclosed: boolean;
  readonly unmatchedClose: boolean;
};

/**
 * A program's statements: each line, or the lines a bracket or a string left open joined to the
 * one that closes it. Blank and comment lines are left out, and so is what `keep` leaves out.
 *
 * @internal
 */
export function scanOpenUIStatements(program: string, keep: OpenUIKeep = "all"): OpenUIScan {
  const stmts: string[] = [];
  let current = "";
  let quote = "";
  let escaped = false;
  let depth = 0;
  let unmatchedClose = false;

  const lines = program.split("\n");
  if (keep === "finished") {
    // What follows the last newline is still being written.
    lines.pop();
  }
  for (const line of lines) {
    if (!quote && depth === 0) {
      const trimmed = line.trim();
      if (!trimmed || trimmed.startsWith("//") || trimmed.startsWith("#")) {
        continue;
      }
    }
    current = current ? `${current}\n${line}` : line;
    for (let i = 0; i < line.length; i++) {
      const ch = line[i]!;
      if (escaped) {
        escaped = false;
        continue;
      }
      if (quote) {
        if (ch === "\\") {
          escaped = true;
        } else if (ch === quote) {
          quote = "";
        }
        continue;
      }
      if (ch === "/" && line[i + 1] === "/") {
        break;
      }
      if (ch === '"' || ch === "'") {
        quote = ch;
      } else if (ch === "(" || ch === "[" || ch === "{") {
        depth++;
      } else if (ch === ")" || ch === "]" || ch === "}") {
        if (depth > 0) {
          depth--;
        } else {
          unmatchedClose = true;
        }
      }
    }
    if (!quote && depth === 0) {
      const finished = current.trim();
      if (finished) {
        stmts.push(finished);
      }
      current = "";
    }
  }
  const tail = current.trim();
  if (tail && keep === "all") {
    stmts.push(tail);
  }
  return { statements: stmts, unclosed: !!quote || depth !== 0, unmatchedClose };
}

/**
 * A program's statements, as `scanOpenUIStatements` finds them.
 *
 * @internal
 */
export function splitOpenUIStatements(program: string, keep: OpenUIKeep = "all"): string[] {
  return scanOpenUIStatements(program, keep).statements;
}

/** @internal An `ident = value` statement's two sides, or nothing for any other statement. */
export function parseOpenUIAssignment(stmt: string): { ident: string; rhs: string } | undefined {
  for (let i = 0; i < stmt.length; i++) {
    if (stmt[i] !== "=") {
      continue;
    }
    const prev = i > 0 ? stmt[i - 1] : "";
    if (prev === "!" || prev === "<" || prev === ">" || prev === "=") {
      continue;
    }
    if (stmt[i + 1] === "=") {
      i++;
      continue;
    }
    const ident = stmt.slice(0, i).trim();
    if (!OPENUI_IDENT.test(ident)) {
      return undefined;
    }
    return { ident, rhs: stmt.slice(i + 1).trim() };
  }
  return undefined;
}
