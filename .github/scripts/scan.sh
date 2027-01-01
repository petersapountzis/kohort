#!/usr/bin/env bash
# Scan all four release inventories, even when the first has findings.
set -euo pipefail
failed=0
for image in controller gateway; do
  for arch in amd64 arm64; do
    name="$image-linux-$arch"
    "$GRYPE" "sbom:$name.spdx.json" -o json > "$name.grype.json"
    jq -r --arg name "$name" '
      [.matches[] | .vulnerability | select(.severity == "High" or .severity == "Critical")]
      | unique_by(.id)
      | "\($name): \(length) high or critical advisories, \([.[] | select(.fix.state == "fixed")] | length) with fixes"
    ' "$name.grype.json" | tee -a "$GITHUB_STEP_SUMMARY"
    if jq -e 'any(.matches[].vulnerability; .severity == "Critical" and .fix.state == "fixed")' "$name.grype.json" >/dev/null; then
      echo "::error::$name contains critical vulnerabilities with available fixes"
      failed=1
    fi
  done
done
exit "$failed"
