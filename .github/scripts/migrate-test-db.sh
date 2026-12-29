#!/usr/bin/env bash
# Both jobs start with an empty pgvector test service. Try extension-gated
# migrations first, then apply every required file in schema directory order.
# Report all hard failures even when more than one migration fails.
set -uo pipefail
: "${DATABASE_URL:?Missing test database URL}"
hard_files=()
fail=0
for f in internal/engine/jobs/schema/*.sql internal/hunt/schema/*.sql; do
  if head -1 "$f" | grep -q "^-- soft"; then
    psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f "$f" >/dev/null 2>&1 \
      || echo "soft migration skipped (extension absent): $f"
  else
    hard_files+=("$f")
  fi
done
for f in "${hard_files[@]}"; do
  psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f "$f" \
    || { echo "::error::hard migration failed: $f"; fail=1; }
done
[ "$fail" -eq 0 ] || { echo "::error::one or more hard migrations failed"; exit 1; }
