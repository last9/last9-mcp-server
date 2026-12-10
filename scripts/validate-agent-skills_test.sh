#!/usr/bin/env bash
set -eu

fixture_dir=$(mktemp -d)
trap 'rm -rf "$fixture_dir"' EXIT
mkdir -p "$fixture_dir/skills/valid" "$fixture_dir/skills/invalid" "$fixture_dir/bin"

cat >"$fixture_dir/bin/skills-ref" <<'EOF'
#!/usr/bin/env bash
[[ "$2" != */invalid ]]
EOF
chmod +x "$fixture_dir/bin/skills-ref"

mkdir -p "$fixture_dir/valid-only/valid"
PATH="$fixture_dir/bin:$PATH" scripts/validate-agent-skills.sh "$fixture_dir/valid-only"

if PATH="$fixture_dir/bin:$PATH" scripts/validate-agent-skills.sh "$fixture_dir/skills"; then
	echo "validator failures must make the script fail" >&2
	exit 1
fi
