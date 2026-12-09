import tseslint from "typescript-eslint";

// Deterministic enforcement of the TypeScript rule in docs/development.md:
// no explicit `any` (tsc --strict alone permits it).
export default [
  {
    files: ["src/**/*.ts", "test/**/*.ts"],
    languageOptions: { parser: tseslint.parser },
    plugins: { "@typescript-eslint": tseslint.plugin },
    rules: { "@typescript-eslint/no-explicit-any": "error" },
  },
];
