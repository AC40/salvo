#!/bin/sh
# Generate the Xcode project, build the app, and optionally test, run or pack it.
#
#   ./build.sh            build (Debug)
#   ./build.sh test       build and run the tests (also writes Snapshots/)
#   ./build.sh run        build, then run against your real machines
#   ./build.sh demo       build, then run against the demo cloud (free, local)
#   ./build.sh check      build, then try the menu bar item and the panel without
#                         a person, on a demo cloud of its own
#   ./build.sh release    build the Release configuration
#   ./build.sh dist       build Release for both kinds of Mac and make
#                         dist/Salvo.dmg and dist/Salvo-macos.zip
#
# If there is a program named `heavy` on the PATH, builds run through it. That
# is a private queue for large builds. You do not need it.
#
# Environment:
#   SIGN_IDENTITY   for `dist`: the identity to sign with, for example
#                   "Developer ID Application: Your Name (TEAMID)". Without
#                   it the app is signed ad hoc, and macOS stops the first
#                   start of a downloaded copy.
#   SALVO_BUILD_DIR the folder for Xcode's build output (default .build). The
#                   dev deploy uses its own, so that it never shares one with
#                   a build or test run in progress.
#   SALVO_NO_SIGN=1 skip Xcode's own signing step. Use it when a build hangs
#                   at "GatherProvisioningInputs": Xcode then waits for the
#                   keychain (a password dialog is open somewhere). `dist`
#                   always signs by itself and never needs this.
set -e
cd "$(dirname "$0")"

HEAVY=""
command -v heavy >/dev/null 2>&1 && HEAVY="heavy"
CONFIG="Debug"
BUILD_DIR="${SALVO_BUILD_DIR:-.build}"
case "$1" in release | dist) CONFIG="Release" ;; esac

xcodegen --quiet

# The app has the same version as the CLI.
VERSION="$(cat ../VERSION)"

xcb() {
  $HEAVY xcodebuild -project Salvo.xcodeproj -scheme Salvo -configuration "$CONFIG" \
    -derivedDataPath "$BUILD_DIR" MARKETING_VERSION="$VERSION" "$@"
}

NOSIGN=""
[ -n "$SALVO_NO_SIGN" ] && NOSIGN="CODE_SIGNING_ALLOWED=NO CODE_SIGNING_REQUIRED=NO"

case "$1" in
  test)
    # Without the program, the end-to-end tests would be skipped.
    [ -x ../bin/salvo ] || make -C .. cli
    xcb test $NOSIGN
    ;;
  dist)
    # Apple and Intel in one app, with a CLI for both. `dist` signs the
    # result itself, below.
    $HEAVY make -C .. universal
    xcb build -destination "generic/platform=macOS" ARCHS="arm64 x86_64" ONLY_ACTIVE_ARCH=NO \
      SALVO_CLI_SOURCE="$(cd .. && pwd)/.build/salvo-universal" CODE_SIGNING_ALLOWED=NO CODE_SIGNING_REQUIRED=NO
    ;;
  *)
    xcb build $NOSIGN
    ;;
esac

APP="$BUILD_DIR/Build/Products/$CONFIG/Salvo.app"
case "$1" in
  run)
    "$APP/Contents/MacOS/Salvo" &
    ;;
  demo)
    ../bin/salvo --demo ls >/dev/null 2>&1 || ../bin/salvo --demo demo-seed --reset
    "$APP/Contents/MacOS/Salvo" --demo &
    ;;
  check)
    WORK="$(mktemp -d)"
    # A home folder of its own too: nothing here may reach the real one. The
    # second variable is the one that the app itself follows.
    mkdir -p "$WORK/home"
    export HOME="$WORK/home" CFFIXED_USER_HOME="$WORK/home"
    export SALVO_DEMO=1 SALVO_DEMO_DIR="$WORK/demo" SALVO_FAKE_DELAY=150
    "$APP/Contents/Helpers/salvo" --demo demo-seed --reset >/dev/null
    STATUS=0
    "$APP/Contents/MacOS/Salvo" --demo --self-check 2>&1 | grep SELFCHECK || STATUS=1
    rm -rf "$WORK"
    [ "$STATUS" = 0 ] || exit 1
    ;;
  dist)
    IDENTITY="${SIGN_IDENTITY:--}"
    STAMP="--timestamp=none"
    [ "$IDENTITY" != "-" ] && STAMP="--timestamp"
    rm -rf dist
    mkdir -p dist/stage
    ditto "$APP" dist/stage/Salvo.app
    ../scripts/notices.sh >dist/stage/Salvo.app/Contents/Resources/THIRD_PARTY_NOTICES.txt
    # Both programs must run on both kinds of Mac.
    for f in MacOS/Salvo Helpers/salvo; do
      lipo "dist/stage/Salvo.app/Contents/$f" -verify_arch arm64 x86_64
    done
    # Inside first, then the app. Hardened runtime on both. The entitlement
    # lets the app send Apple events: it opens a machine in Rex with one.
    codesign --force --options runtime $STAMP --sign "$IDENTITY" --identifier app.salvo.cli dist/stage/Salvo.app/Contents/Helpers/salvo
    codesign --force --options runtime $STAMP --sign "$IDENTITY" \
      --entitlements Resources/Salvo.entitlements dist/stage/Salvo.app
    codesign --verify --deep --strict dist/stage/Salvo.app
    # The zip is for install.sh, the disk image for people.
    ditto -c -k --keepParent dist/stage/Salvo.app dist/Salvo-macos.zip
    ln -s /Applications dist/stage/Applications
    hdiutil create -quiet -volname Salvo -srcfolder dist/stage -ov -format UDZO dist/Salvo.dmg
    [ "$IDENTITY" != "-" ] && codesign --force $STAMP --sign "$IDENTITY" dist/Salvo.dmg
    rm -rf dist/stage
    if [ "$IDENTITY" = "-" ]; then
      echo "Signed ad hoc, not notarized. macOS stops the first start of a downloaded copy; see README.md, \"Release\"."
    else
      echo "Signed with: $IDENTITY"
    fi
    echo "$PWD/dist/Salvo.dmg"
    echo "$PWD/dist/Salvo-macos.zip"
    exit 0
    ;;
esac
echo "Built $APP"
