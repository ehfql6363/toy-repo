@echo off
REM Starts the log analyzer with AI. Edit AI_URL and AI_MODEL below.
REM Local Ollama: keep AI_URL as is. Company AI: put its address, e.g. https://ai.example.local/v1
REM An API key, if needed, goes in the LOG_ANALYZER_AI_KEY environment variable (see README.md), not in this file.
set AI_URL=http://127.0.0.1:11434/v1
set AI_MODEL=qwen2.5:3b
"%~dp0log-analyzer.exe" -ai-url %AI_URL% -ai-model %AI_MODEL%
pause
