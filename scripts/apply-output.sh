#!/usr/bin/env bash
# Filter `tofu apply -no-color` output (stdin) for a public log: which
# resources change, progress, the totals and errors, but not the planned
# values. They hold the private municipality list, also where OpenTofu can't
# hide it (the metadata of helm_release). Values in errors are masked by
# scripts/mask-municipalities.py.
set -euo pipefail

address='[a-z][A-Za-z0-9_-]*(\.[A-Za-z0-9_-]+|\["[^"]*"\]|\[[0-9]+\])+'
grep --line-buffered -E \
  -e "^${address}( \(local-exec\))?: " \
  -e "^  # ${address} (will|must|has|is) " \
  -e '^(Plan: |No changes\.|Apply complete!|Acquiring state lock|Releasing state lock)' \
  -e '^(╷|│|╵|Error|Warning)' \
  || [ "$?" -eq 1 ]
