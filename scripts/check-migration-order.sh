#!/usr/bin/env bash
# Fails when this branch adds a migration numbered at or below the newest migration on the base
# branch. Production applies main's migrations as they merge, and goose refuses a missing
# migration below the database's version, so such a file crashes the backend's migrate step
# (chart 0.1.466: #633's 01250 merged after #639's 01320). Renumber it above the base's newest.
# Usage: scripts/check-migration-order.sh <base ref>, run from the repository root.
set -euo pipefail
base=${1:?usage: check-migration-order.sh <base ref>}
dir=server/internal/db/migrations
num() { basename "$1" | sed -E 's/^([0-9]+)_.*/\1/' | sed -E 's/^0+//'; }

newest=0
while IFS= read -r f; do
  n=$(num "$f"); [ -n "$n" ] && [ "$n" -gt "$newest" ] && newest=$n
done < <(git ls-tree --name-only "$base" "$dir/" | grep -E '\.sql$')

bad=0
while IFS= read -r f; do
  [ -n "$f" ] || continue
  n=$(num "$f")
  if [ "$n" -le "$newest" ]; then
    echo "::error file=$f::$f is numbered at or below $base's newest migration ($newest); renumber it above."
    bad=1
  fi
done < <(git diff --name-only --diff-filter=AR "$base"...HEAD -- "$dir/" | grep -E '\.sql$' || true)
exit $bad
