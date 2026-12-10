// The public API of the React and React Native views, as their built declarations resolve it:
// every export of every entry, with its kind and its type spelled out. Moving code into the
// core's `./react` entry re-exports it from there, which changes the declaration files but not
// what an app sees, so this is what tells a move from a change of API.
//
//   node sdks/scripts/api-snapshot.mjs           writes <package>/api.snapshot.txt
//   node sdks/scripts/api-snapshot.mjs --check   fails, showing the difference, if one is out of date
//
// Run after `yarn sdk:build`: it reads each package's `dist`.

import { readFileSync, writeFileSync, existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";

const sdks = join(dirname(fileURLToPath(import.meta.url)), "..");
const packages = ["react", "react-native"];
const check = process.argv.includes("--check");

const FORMAT =
  ts.TypeFormatFlags.NoTruncation |
  ts.TypeFormatFlags.UseSingleQuotesForStringLiteralType |
  ts.TypeFormatFlags.WriteArrayAsGenericType;

/** A type as text, without the file it was declared in, which a move changes. */
const spelled = (checker, type, node, flags = 0) =>
  checker.typeToString(type, node, FORMAT | flags).replace(/import\("[^"]*"\)\./g, "");

// A type TypeScript expands past this many characters (a deep theme, Markdown rules) is written
// as it is declared instead: where TypeScript stops expanding one depends on the length of the
// checkout's path, so the expansion would differ between machines.
const LONGEST_TYPE = 2000;

/** A member's type, resolved, or as declared where the resolved one is too long to compare. */
function memberType(checker, property, node) {
  const resolved = spelled(checker, checker.getTypeOfSymbolAtLocation(property, node), node);
  const declared = property.valueDeclaration?.type?.getText();
  return resolved.length > LONGEST_TYPE && declared ? `${declared} (as declared)` : resolved;
}

const kindOf = (symbol) => {
  const { flags } = symbol;
  if (flags & ts.SymbolFlags.Class) return "class";
  if (flags & ts.SymbolFlags.Function) return "function";
  if (flags & ts.SymbolFlags.Enum) return "enum";
  if (flags & ts.SymbolFlags.Variable) return "const";
  if (flags & ts.SymbolFlags.Interface) return "interface";
  if (flags & ts.SymbolFlags.TypeAlias) return "type";
  return "other";
};

/** The members of an object type, one per line, sorted. */
function members(checker, type, node) {
  // An array's members are the language's, and its well-known symbols carry ids that change
  // whenever anything is added: the type line above already says what it holds.
  if (checker.isArrayType(type) || checker.isTupleType(type)) {
    return [];
  }
  return checker
    .getPropertiesOfType(type)
    .filter((property) => !property.name.startsWith("#") && !property.name.startsWith("__@"))
    .map((property) => {
      const optional = property.flags & ts.SymbolFlags.Optional ? "?" : "";
      return `    ${property.name}${optional}: ${memberType(checker, property, node)}`;
    })
    .sort();
}

// A plain object type: its members are listed one per line, sorted, so the order its fields were
// written in (a spread of shared fields first, say) does not count as a change.
// Written as an object literal, or named by one of Stream's packages.
function isOwn(type) {
  const declaration = type.aliasSymbol?.declarations?.[0];
  return declaration ? /[\\/]@stream-io[\\/]|[\\/]sdks[\\/]/.test(declaration.getSourceFile().fileName) : true;
}

function isPlainObjectType(checker, type) {
  // An intersection of the SDKs' own plain objects, such as one type's fields and a few more, is
  // their fields. One with a platform's props, such as a view's, stays as it is written.
  if (type.flags & ts.TypeFlags.Intersection) {
    return type.types.every((part) => isPlainObjectType(checker, part) && isOwn(part));
  }
  return (
    !!(type.flags & ts.TypeFlags.Object) &&
    !checker.isArrayType(type) &&
    !checker.isTupleType(type) &&
    type.getCallSignatures().length === 0 &&
    type.getConstructSignatures().length === 0 &&
    !!(type.objectFlags & (ts.ObjectFlags.Anonymous | ts.ObjectFlags.Mapped))
  );
}

function describe(checker, exported, node) {
  const symbol = exported.flags & ts.SymbolFlags.Alias ? checker.getAliasedSymbol(exported) : exported;
  const kind = kindOf(symbol);
  const lines = [];
  if (symbol.flags & ts.SymbolFlags.Value) {
    const type = checker.getTypeOfSymbolAtLocation(symbol, node);
    const plain = kind !== "class" && isPlainObjectType(checker, type);
    lines.push(`${kind} ${exported.name}: ${plain ? "{…}" : spelled(checker, type, node)}`);
    if (plain) {
      lines.push(...members(checker, type, node));
    }
    if (kind === "class") {
      // Its constructor and its static members, then what an instance has.
      const constructor = checker.getTypeOfSymbolAtLocation(symbol, node);
      for (const signature of constructor.getConstructSignatures()) {
        lines.push(`    new${checker.signatureToString(signature, node, FORMAT).replace(/import\("[^"]*"\)\./g, "")}`);
      }
      // Its own statics only: those it inherits, such as `Error`'s, are the runtime's types.
      const statics = [];
      symbol.exports?.forEach((member, name) => {
        if (name === "prototype" || !(member.flags & (ts.SymbolFlags.Property | ts.SymbolFlags.Method | ts.SymbolFlags.Accessor))) return;
        statics.push(`    static ${member.name}: ${memberType(checker, member, node)}`);
      });
      lines.push(...statics.sort());
      lines.push(...members(checker, checker.getDeclaredTypeOfSymbol(symbol), node));
    }
  }
  if (symbol.flags & (ts.SymbolFlags.Interface | ts.SymbolFlags.TypeAlias)) {
    const type = checker.getDeclaredTypeOfSymbol(symbol);
    const typeKind = symbol.flags & ts.SymbolFlags.Interface ? "interface" : "type";
    const params = type.aliasTypeArguments ?? type.typeParameters ?? [];
    const generic = params.length ? `<${params.map((param) => spelled(checker, param, node)).join(", ")}>` : "";
    const plain = isPlainObjectType(checker, type);
    const body =
      typeKind === "type" ? (plain ? "{…}" : spelled(checker, type, node, ts.TypeFormatFlags.InTypeAlias)) : "";
    lines.push(`${typeKind} ${exported.name}${generic}${body ? ` = ${body}` : ""}`);
    if ((type.flags & ts.TypeFlags.Object || plain) && !(symbol.flags & ts.SymbolFlags.Value)) {
      lines.push(...members(checker, type, node));
    }
  }
  if (lines.length === 0) lines.push(`${kind} ${exported.name}`);
  return lines.join("\n");
}

function snapshot(name) {
  const root = join(sdks, name);
  const manifest = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
  const entries = Object.entries(manifest.exports)
    .filter(([, target]) => typeof target === "object" && target.types)
    .map(([path, target]) => [path, join(root, target.types)]);
  for (const [, file] of entries) {
    if (!existsSync(file)) throw new Error(`${file} is missing: run yarn sdk:build first`);
  }
  const program = ts.createProgram(
    entries.map(([, file]) => file),
    {
      target: ts.ScriptTarget.ES2023,
      module: ts.ModuleKind.ESNext,
      moduleResolution: ts.ModuleResolutionKind.Bundler,
      jsx: ts.JsxEmit.ReactJSX,
      strict: true,
      exactOptionalPropertyTypes: true,
      skipLibCheck: true,
      noEmit: true,
      lib: ["lib.es2023.d.ts", "lib.dom.d.ts"],
    },
  );
  const checker = program.getTypeChecker();
  const out = [];
  for (const [path, file] of entries) {
    const source = program.getSourceFile(file);
    const module = source && checker.getSymbolAtLocation(source);
    if (!module) throw new Error(`no module for ${file}`);
    out.push(`## ${manifest.name}${path === "." ? "" : path.slice(1)}`);
    const exported = checker.getExportsOfModule(module).sort((a, b) => a.name.localeCompare(b.name));
    for (const symbol of exported) out.push(describe(checker, symbol, source));
    out.push("");
  }
  return out.join("\n");
}

let stale = false;
for (const name of packages) {
  const file = join(sdks, name, "api.snapshot.txt");
  const now = snapshot(name);
  if (!check) {
    writeFileSync(file, now);
    console.log(`wrote ${file}`);
    continue;
  }
  const before = existsSync(file) ? readFileSync(file, "utf8") : "";
  if (before !== now) {
    stale = true;
    const was = new Set(before.split("\n"));
    const is = new Set(now.split("\n"));
    console.error(`${name}: the public API changed. Review it, then run node sdks/scripts/api-snapshot.mjs`);
    for (const line of before.split("\n")) if (!is.has(line)) console.error(`- ${line}`);
    for (const line of now.split("\n")) if (!was.has(line)) console.error(`+ ${line}`);
  }
}
if (stale) process.exit(1);
