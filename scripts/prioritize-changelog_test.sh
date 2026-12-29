#!/usr/bin/env bash

set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
fixture=$(mktemp)
trap 'rm -f "$fixture"' EXIT

check_fixed_merge() {
  local incoming=$1
  local before=$2
  local expected=$3

  printf '## [Unreleased]\n\n### Fixed\n%s- branch fix (#12).\n\n## [1.0.0] - 2026-01-01\n\n### Fixed\n- released fix (#12).\n' "$before" >"$fixture"

  "$repo_root/scripts/prioritize-changelog.sh" 12 "$fixture"
  "$repo_root/scripts/prioritize-changelog.sh" 12 "$fixture"

  actual=$(awk '/^### Fixed$/ { found++ } found == 1 { print } found == 1 && /^$/ { exit }' "$fixture")
  if [[ $actual != "$expected" ]]; then
    echo "$incoming incoming Fixed entries:" >&2
    diff -u <(printf '%s\n' "$expected") <(printf '%s\n' "$actual")
    exit 1
  fi
}

check_fixed_merge 0 '' $'### Fixed\n- branch fix (#12).'
check_fixed_merge 1 $'- incoming fix (#20).\n' $'### Fixed\n- branch fix (#12).\n- incoming fix (#20).'
check_fixed_merge 2 $'- incoming fix (#21).\n- incoming fix (#20).\n' $'### Fixed\n- branch fix (#12).\n- incoming fix (#21).\n- incoming fix (#20).'

check_heading_order() {
  local name=$1
  local sections=$2
  local want=$3

  printf '## [Unreleased]\n\n%s\n## [1.0.0] - 2026-01-01\n\n### Changed\n- released change (#9).\n\n### Added\n- released add (#9).\n' "$sections" >"$fixture"

  if "$repo_root/scripts/prioritize-changelog.sh" 12 "$fixture" 2>/dev/null; then
    got=pass
  else
    got=fail
  fi
  if [[ $got != "$want" ]]; then
    echo "$name: want $want, got $got" >&2
    exit 1
  fi
}

check_heading_order 'all sections in order' $'### Added\n- a (#12).\n\n### Fixed\n- f (#12).\n\n### Changed\n- c (#12).\n' pass
check_heading_order 'Fixed omitted' $'### Added\n- a (#12).\n\n### Changed\n- c (#12).\n' pass
check_heading_order 'only Changed' $'### Changed\n- c (#12).\n' pass
check_heading_order 'Fixed merged below Changed' $'### Changed\n- c (#12).\n\n### Fixed\n- f (#20).\n' fail
check_heading_order 'Added below Fixed' $'### Fixed\n- f (#12).\n\n### Added\n- a (#20).\n' fail
check_heading_order 'duplicate Fixed' $'### Fixed\n- f (#12).\n\n### Changed\n- c (#12).\n\n### Fixed\n- f (#20).\n' fail
