#!/usr/bin/env bash
# Builds ClaudeUsageMonitor.exe from any OS with Go 1.24+ and Python 3 with Pillow.
# No C compiler is needed.
set -euo pipefail
cd "$(dirname "$0")"
export GOPROXY=off GOFLAGS=-mod=mod GOSUMDB=off CGO_ENABLED=0

[ -f assets/app.ico ] || python3 tools/make_icon.py assets/app.ico
python3 tools/make_syso.py assets/app.ico assets/app.manifest rsrc_windows_amd64.syso

mkdir -p dist
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H windowsgui -s -w" -o dist/ClaudeUsageMonitor.exe .
python3 tools/check_exe.py dist/ClaudeUsageMonitor.exe
