#!/usr/bin/env bash
# rename.sh NewName — rename the product everywhere (server, desktop client, docs, tools) in one go.
#   NewName: letters and digits, starting with a capital (e.g. "Nimbus"). The lowercase form is used for the command,
#   folders, env prefix (NIMBUS_DATA_DIR) and the cookie; the uppercase form for env names.
# The current name is read from server/core/brand.json. Run from anywhere; it works on the tree it sits in.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
NEW="${1:-}"
[[ "$NEW" =~ ^[A-Z][A-Za-z0-9]{1,30}$ ]] || { echo "usage: $0 NewName   (letters/digits, starts with a capital)"; exit 2; }
OLD="$(sed -n 's/.*"name": *"\([^"]*\)".*/\1/p' "$ROOT/server/core/brand.json" | head -1)"
[ -n "$OLD" ] || { echo "cannot read the current name from server/core/brand.json"; exit 1; }
[ "$OLD" != "$NEW" ] || { echo "already called $NEW"; exit 0; }
old_l="$(tr '[:upper:]' '[:lower:]' <<<"$OLD")"; new_l="$(tr '[:upper:]' '[:lower:]' <<<"$NEW")"
old_u="$(tr '[:lower:]' '[:upper:]' <<<"$OLD")"; new_u="$(tr '[:lower:]' '[:upper:]' <<<"$NEW")"

# every text file of the product (no .git, no build output, no binaries)
mapfile -d '' FILES < <(find "$ROOT" \( -name .git -o -name out -o -name node_modules \) -prune -o -type f \
  \( -name '*.js' -o -name '*.json' -o -name '*.html' -o -name '*.css' -o -name '*.md' -o -name '*.txt' -o -name '*.go' \
     -o -name '*.mod' -o -name '*.sh' -o -name '*.ps1' -o -name '*.py' -o -name '*.svg' -o -name '*.cmd' -o -name '*.command' -o -name LICENSE -o -name 'README*' \) -print0)
n=0
for f in "${FILES[@]}"; do
  case "$f" in */tools/rename.sh) continue ;; esac
  if grep -qE "(^|[^A-Za-z])($OLD|$old_l|$old_u)([^a-z]|$)" "$f"; then
    # whole-word forms only: Wisp / wisp / WISP, also inside wisp_s, WISP_DATA_DIR, wisp-server, .wisp-part
    perl -pi -e "s/(?<![A-Za-z])$OLD(?![a-z])/$NEW/g; s/(?<![A-Za-z])$old_u(?![A-Za-z])/$new_u/g; s/(?<![A-Za-z])$old_l(?![a-z])/$new_l/g" "$f"
    n=$((n+1))
  fi
done
echo "renamed $OLD -> $NEW in $n files"
left="$(grep -rlE "(^|[^A-Za-z])($OLD|$old_l|$old_u)([^a-z]|$)" "$ROOT/server" "$ROOT/client" "$ROOT/tools" "$ROOT"/*.md 2>/dev/null | grep -v '/\.git/' | grep -v 'tools/rename.sh' || true)"
if [ -n "$left" ]; then echo "still mentions $OLD:"; echo "$left"; exit 1; fi
echo "no mention of $OLD left. Rebuild the packages with tools/package.sh."
