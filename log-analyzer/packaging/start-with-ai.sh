#!/bin/sh
# Starts the log analyzer with AI. Edit AI_URL and AI_MODEL below.
# An API key, if needed, goes in the LOG_ANALYZER_AI_KEY environment variable, not in this file.
AI_URL=http://127.0.0.1:11434/v1
AI_MODEL=qwen2.5:3b
exec "$(dirname "$0")/log-analyzer" -ai-url "$AI_URL" -ai-model "$AI_MODEL" "$@"
