// One planted violation for each TypeScript size and complexity limit, each at
// the smallest size the limit refuses. The gate package requires every one of
// them to keep firing in this test-file copy, so a limit that is loosened,
// switched off, or excluded for test files fails the build. Nothing imports this
// module, and no test run collects it.

// Cyclomatic complexity 11, two of it from switch cases.
export function cyclomatic(n: number): number {
  let m = n;
  if (m === 0) {
    m += 1;
  }
  if (m === 1) {
    m += 1;
  }
  if (m === 2) {
    m += 1;
  }
  if (m === 3) {
    m += 1;
  }
  if (m === 4) {
    m += 1;
  }
  if (m === 5) {
    m += 1;
  }
  if (m === 6) {
    m += 1;
  }
  if (m === 7) {
    m += 1;
  }
  // Two cases of a switch: a count of the whole switch as one would miss it.
  switch (m) {
    case 8:
      m += 1;
      break;
    case 9:
      m += 1;
      break;
  }
  return m;
}

// 6 parameters.
export function parameters(
  a0: number,
  a1: number,
  a2: number,
  a3: number,
  a4: number,
  a5: number,
): number {
  return a0 + a1 + a2 + a3 + a4 + a5;
}

// 61 lines, one of them a comment and one blank, so a count that skips either misses it.
export function long(): number {
  let m = 0;
  // This comment line and the blank line below count toward the limit.

  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  m += 1;
  return m;
}

// Cognitive complexity 16.
export function cognitive(n: number): number {
  let m = n;
  if (m > 0 && m < 100) {
    m += 1;
  }
  if (m > 1 && m < 101) {
    m += 1;
  }
  if (m > 2 && m < 102) {
    m += 1;
  }
  if (m > 3 && m < 103) {
    m += 1;
  }
  if (m > 4 && m < 104) {
    m += 1;
  }
  if (m > 5 && m < 105) {
    m += 1;
  }
  if (m > 6 && m < 106) {
    m += 1;
  }
  if (m > 7 && m < 107) {
    m += 1;
  }
  return m;
}

// The comment lines below pad this file to 401 lines, one more than max-lines
// allows.
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
