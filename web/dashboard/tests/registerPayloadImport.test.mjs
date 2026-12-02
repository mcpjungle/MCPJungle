import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import ts from "typescript";

const source = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
const ast = ts.createSourceFile("App.tsx", source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
const names = [
  "createEmptyPair",
  "createInitialRegisterForm",
  "rowsToMap",
  "splitArgs",
  "buildRegisterPayload",
];
const helpers = ast.statements.filter(
  (node) => ts.isFunctionDeclaration(node) && names.includes(node.name?.text),
);
assert.equal(helpers.length, names.length);
const { outputText } = ts.transpileModule(helpers.map((node) => node.getText(ast)).join("\n"), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.None },
});
const { createInitialRegisterForm, buildRegisterPayload } = new Function(
  outputText + "\nreturn { createInitialRegisterForm, buildRegisterPayload };",
)();

const imported = {
  name: "args-check",
  transport: "stdio",
  command: "node",
  args: ["", "  padded  ", "multi\nline"],
  session_mode: "stateful",
};
const form = {
  ...createInitialRegisterForm(),
  ...imported,
  args_text: imported.args.join("\n"),
};
const payload = buildRegisterPayload(form, imported);
assert.deepEqual(payload.args, imported.args);
assert.notEqual(payload.args, imported.args);
assert.equal(payload.session_mode, "stateful");
assert.deepEqual(
  buildRegisterPayload({ ...form, args_text: "-y\nchanged" }, imported).args,
  ["-y", "changed"],
);
assert.deepEqual(buildRegisterPayload({ ...form, args_text: "-y\nmanual" }).args, [
  "-y",
  "manual",
]);
console.log("Imported registration payload tests passed.");
