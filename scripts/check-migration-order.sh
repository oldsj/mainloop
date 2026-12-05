#!/usr/bin/env bash
# Fails when this branch adds a migration numbered at or below the newest migration on the base
# branch. Production applies main's migrations as they merge, and goose refuses a missing
# migration below the database's version, so such a file crashes the backend's migrate step
# (chart 0.1.466: #633's 01250 merged after #639's 01320). Renumber it above the base's newest.
# Usage: scripts/check-migration-order.sh <base ref>, run from the repository root.
set -euo pipefail
base="${1:?usage: check-migration-order.sh <base ref>}"
dir="server/internal/db/migrations"

num() {
  local name
  name="$(basename "${1}")"
  name="${name%%_*}"
  echo "$((10#${name}))"
}

base_files="$(git ls-tree --name-only "${base}" "${dir}/")"
added="$(git diff --name-only --diff-filter=AR "${base}...HEAD" -- "${dir}/")"

newest=0
while IFS= read -r f; do
  [[ ${f} == *.sql ]] || continue
  n="$(num "${f}")"
  if [[ ${n} -gt ${newest} ]]; then newest="${n}"; fi
done <<<"${base_files}"

bad=0
while IFS= read -r f; do
  [[ -n ${f} ]] || continue
  n="$(num "${f}")"
  if [[ ${n} -le ${newest} ]]; then
    echo "::error file=${f}::${f} is numbered at or below ${base}'s newest migration (${newest}); renumber it above."
    bad=1
  fi
done <<<"${added}"
exit "${bad}"
