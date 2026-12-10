#!/usr/bin/env bash
# Builds the Go Proton API core (android/mobilebridge/ -> internal/api) into
# android/app/libs/pvpncore.aar using gomobile.
#
# Prerequisites:
#   - Go (same version as go.mod)
#   - golang.org/x/mobile/cmd/gomobile + gobind on PATH:
#       go install golang.org/x/mobile/cmd/gomobile@latest
#       go install golang.org/x/mobile/cmd/gobind@latest
#       gomobile init
#     (the module also carries the gobind tool directive; see go.mod)
#   - Android SDK with platform 35 and NDK (ANDROID_HOME or ~/Android/Sdk)
set -euo pipefail

cd "$(dirname "$0")/.."
export ANDROID_HOME="${ANDROID_HOME:-$HOME/Android/Sdk}"
export PATH="$PATH:$HOME/go/bin"

mkdir -p android/app/libs
gomobile bind -target=android -androidapi 26 \
    -o android/app/libs/pvpncore.aar ./android/mobilebridge
echo "Wrote android/app/libs/pvpncore.aar"
