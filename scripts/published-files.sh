#!/usr/bin/env bash
# published-files.sh — print the tracked files the publish ships, one per line.
#
# Derived from the arrays in published-paths.sh, as every other consumer of
# the published set is: the allowlisted directories, docs files, root files
# and scripts, minus what DENY_PATHS holds back. The gate package reads the
# list to keep the baseline entries of held-back paths out of the published
# baseline.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
# shellcheck source=scripts/published-paths.sh
source scripts/published-paths.sh
excludes=()
for denied in ${DENY_PATHS[@]+"${DENY_PATHS[@]}"}; do
  excludes+=(":(exclude)${denied%/}")
done
git ls-files -- "${ALLOW_DIRS[@]}" "${ALLOW_DOC_FILES[@]}" "${ALLOW_ROOT_FILES[@]}" \
  "${ALLOW_SCRIPTS[@]}" "${excludes[@]}"
