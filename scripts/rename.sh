#!/usr/bin/env bash
# Renames the application.
#
#   scripts/rename.sh <slug> [Display Name]
#
# <slug> is lower case letters, digits and dashes, e.g. "tunerlist". It
# becomes the Go module path, binary, image and directory names. The
# environment prefix is derived from it (TUNERLIST_) and the display name
# defaults to the slug.
#
# It rewrites three spellings of the current name: the slug (bunnycast), the
# environment prefix (BUNNYCAST) and the display name (BunnyCast). Run it from a
# clean git tree so the result is easy to review with `git diff`.
set -euo pipefail

old_slug=bunnycast
old_env=BUNNYCAST
old_display=BunnyCast

new_slug=${1:-}
new_display=${2:-$new_slug}
if [[ ! $new_slug =~ ^[a-z][a-z0-9-]*$ ]]; then
  echo "usage: $0 <slug> [Display Name]   (slug: lower case letters, digits, dashes)" >&2
  exit 2
fi
new_env=$(tr 'a-z-' 'A-Z_' <<<"$new_slug")

cd "$(dirname "$0")/.."

# Every tracked text file, plus untracked ones not ignored.
mapfile -d '' files < <(git ls-files -z --cached --others --exclude-standard)
for f in "${files[@]}"; do
  [[ -f $f ]] || continue
  grep -Iq . "$f" 2>/dev/null || continue # skip binary files
  if grep -q -e "$old_slug" -e "$old_env" -e "$old_display" "$f"; then
    # Display name first: it contains the slug's letters in another case.
    sed -i \
      -e "s/${old_display}/${new_display//\//\\/}/g" \
      -e "s/${old_env}/${new_env}/g" \
      -e "s/${old_slug}/${new_slug}/g" \
      "$f"
  fi
done

if [[ -d cmd/$old_slug ]]; then
  git mv "cmd/$old_slug" "cmd/$new_slug" 2>/dev/null || mv "cmd/$old_slug" "cmd/$new_slug"
fi

echo "Renamed $old_slug -> $new_slug (env ${new_env}_, display \"$new_display\")."
echo "Review with: git diff --stat && go build ./... && task test"
