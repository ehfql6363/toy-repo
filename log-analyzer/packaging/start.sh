#!/bin/sh
# Starts the log analyzer without AI and opens it in the browser.
exec "$(dirname "$0")/log-analyzer" "$@"
