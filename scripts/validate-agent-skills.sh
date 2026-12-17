#!/usr/bin/env bash
set -eu

skills_dir=${1:-skills}
for skill_dir in "$skills_dir"/*/; do
	skills-ref validate "${skill_dir%/}"
done
