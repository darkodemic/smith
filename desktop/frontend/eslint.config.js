import js from "@eslint/js";
import globals from "globals";
import reactHooks from "eslint-plugin-react-hooks";
import tseslint from "typescript-eslint";

// The rules that matter here are the ones under "no-restricted-syntax":
// text from the daemon or a sandbox is untrusted (ADR-0041 D6) and reaches
// the page as text nodes only, so no file of this frontend may insert HTML,
// and none may build an address from data: a link or an image source made
// of untrusted text is a way out of the window or into a script. The
// selectors cover the named sinks in every spelling the syntax allows
// (a property, a computed member, an object key, a JSX attribute); they
// are a net for mistakes, not a proof, which is why the screens are also
// tested with hostile strings.
const html = "No raw HTML: daemon and sandbox text is untrusted (ADR-0041 D6). Render it as text.";
const address = "No address built from data: daemon and sandbox text is untrusted (ADR-0041 D6). Use the router's Link.";
const sinks = "innerHTML|outerHTML|srcdoc|srcDoc|dangerouslySetInnerHTML";
const calls = "insertAdjacentHTML|write|writeln|setHTMLUnsafe|parseHTMLUnsafe|createContextualFragment";
const noHtmlInsertion = [
  { selector: `JSXAttribute[name.name=/^(${sinks})$/]`, message: html },
  { selector: `AssignmentExpression[left.property.name=/^(${sinks})$/]`, message: html },
  { selector: `AssignmentExpression[left.computed=true][left.property.value=/^(${sinks})$/]`, message: html },
  { selector: `Property[key.name=/^(${sinks})$/]`, message: html },
  { selector: `Property[key.value=/^(${sinks})$/]`, message: html },
  { selector: `CallExpression[callee.property.name=/^(${calls})$/]`, message: html },
  { selector: `CallExpression[callee.computed=true][callee.property.value=/^(${calls})$/]`, message: html },
  { selector: "JSXAttribute[name.name=/^(href|src)$/] > JSXExpressionContainer", message: address },
  // `action` is also the name of a prop of this frontend's own components,
  // so it is the attribute of the three elements that submit. `formAction`
  // is nobody's prop: it is refused on every element, a component that
  // passes its props on to a button among them.
  { selector: "JSXOpeningElement[name.name=/^(form|button|input)$/] > JSXAttribute[name.name='action'] > JSXExpressionContainer", message: address },
  { selector: "JSXAttribute[name.name='formAction']", message: address },
  { selector: "AssignmentExpression[left.property.name=/^(href|src)$/]", message: address },
  { selector: "CallExpression[callee.object.name='window'][callee.property.name='open']", message: address },
];

export default tseslint.config(
  { ignores: ["dist", "bindings", "node_modules"] },
  {
    extends: [js.configs.recommended, ...tseslint.configs.recommended],
    files: ["**/*.{ts,tsx}"],
    languageOptions: { ecmaVersion: 2022, globals: globals.browser },
    plugins: { "react-hooks": reactHooks },
    rules: {
      ...reactHooks.configs.recommended.rules,
      "no-restricted-syntax": ["error", ...noHtmlInsertion],
      "no-eval": "error",
      "no-implied-eval": "error",
      "no-new-func": "error",
    },
  },
);
