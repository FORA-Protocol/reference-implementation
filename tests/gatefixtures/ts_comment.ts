// @ts-nocheck
// Each TypeScript directive comment tsc honours, on a line oxlint's
// typescript/ban-ts-comment must keep reporting. The gate requires each finding,
// so switching the rule off fails the build. Nothing imports this module.

// @ts-ignore
export const ignored: number = 1;

// @ts-expect-error
export const expected: number = 2;
