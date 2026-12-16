#!/usr/bin/env bash
# Builds the small ffmpeg that ships in the jamix downloads.
#
# jamix uses ffmpeg for one job: record from an audio input and write a WAV
# file. So this build has the audio inputs (DirectShow on Windows,
# AVFoundation on a Mac, ALSA on Linux), plain PCM audio, the WAV writer, and a test tone
# for checking itself. Nothing else: no video, no network, no codecs.
#
# It is configured without --enable-gpl, --enable-nonfree or
# --enable-version3, which makes it LGPL 2.1 or later.
#
#   packaging/build-ffmpeg.sh windows <out-dir>   (on Linux, needs mingw-w64)
#   packaging/build-ffmpeg.sh mac <out-dir>       (on a Mac, needs Xcode tools)
#   packaging/build-ffmpeg.sh linux <out-dir>     (on Linux, needs libasound2-dev; builds for this machine's processor)
set -euo pipefail

VERSION=8.1.4
SHA256=8155bdaf6640bfcec206d543a152832d1737a225eb64edf7d9e4f912f0f04bac
URL=https://ffmpeg.org/releases/ffmpeg-$VERSION.tar.xz

target=${1:?windows, mac or linux}
out=${2:?output folder}
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d)

COMMON=(
  --disable-everything --disable-autodetect
  --disable-doc --disable-debug --disable-network
  --disable-ffplay --disable-ffprobe
  --disable-shared --enable-static --enable-small
  --enable-protocol=file,pipe
  --enable-muxer=wav --enable-demuxer=wav
  --enable-encoder=pcm_s16le,pcm_s24le,pcm_s32le,pcm_f32le
  --enable-decoder=pcm_u8,pcm_s16le,pcm_s24le,pcm_s32le,pcm_f32le,pcm_f64le,pcm_s16be,pcm_s24be,pcm_s32be,pcm_f32be,pcm_f64be
  --enable-filter=aresample,aformat,anull,pan,sine
  --enable-indev=lavfi
)

cd "$work"
curl -fsSL -o ffmpeg.tar.xz "$URL"
if command -v sha256sum >/dev/null; then sum=$(sha256sum ffmpeg.tar.xz | cut -d' ' -f1); else sum=$(shasum -a 256 ffmpeg.tar.xz | cut -d' ' -f1); fi
if [ "$sum" != "$SHA256" ]; then echo "ffmpeg source checksum mismatch: $sum" >&2; exit 1; fi
tar -xJf ffmpeg.tar.xz
src=$work/ffmpeg-$VERSION
jobs=$( (nproc || sysctl -n hw.ncpu) 2>/dev/null)

build() { # build <dir> <configure args...>
  local dir=$1; shift
  mkdir -p "$dir" && cd "$dir"
  "$src/configure" "${COMMON[@]}" "$@" || { tail -40 ffbuild/config.log; exit 1; }
  make -j"$jobs"
  cd "$work"
}

case $target in
windows)
  WIN=(--arch=x86_64 --target-os=mingw32 --cross-prefix=x86_64-w64-mingw32- --disable-x86asm --enable-indev=dshow --extra-ldflags=-static)
  build "$work/win" "${WIN[@]}"
  x86_64-w64-mingw32-strip "$work/win/ffmpeg.exe"
  cp "$work/win/ffmpeg.exe" "$out/ffmpeg.exe"
  extra="${WIN[*]}"
  ;;
mac)
  MAC=(--target-os=darwin --enable-avfoundation --enable-indev=avfoundation --extra-cflags=-mmacosx-version-min=11.0 --extra-ldflags=-mmacosx-version-min=11.0)
  build "$work/arm64" "${MAC[@]}" --arch=arm64 --enable-cross-compile "--cc=clang -arch arm64" "--objcc=clang -arch arm64"
  build "$work/x86_64" "${MAC[@]}" --arch=x86_64 --enable-cross-compile "--cc=clang -arch x86_64" "--objcc=clang -arch x86_64" --disable-x86asm
  lipo -create -output "$out/ffmpeg" "$work/arm64/ffmpeg" "$work/x86_64/ffmpeg"
  strip "$out/ffmpeg"
  codesign --force --sign - "$out/ffmpeg"
  extra="${MAC[*]} (built once for arm64 and once for x86_64 with --disable-x86asm, then joined)"
  ;;
linux)
  # Uses the system's own ALSA library (libasound.so.2), which every Linux
  # with sound has; it is not copied into the program.
  LIN=(--target-os=linux --enable-alsa --enable-indev=alsa --disable-x86asm)
  build "$work/linux" "${LIN[@]}"
  strip "$work/linux/ffmpeg"
  cp "$work/linux/ffmpeg" "$out/ffmpeg"
  extra="${LIN[*]}"
  ;;
*) echo "unknown target $target" >&2; exit 2 ;;
esac

cp "$src/COPYING.LGPLv2.1" "$out/ffmpeg-LICENSE.txt"
cat > "$out/ffmpeg-NOTICE.txt" <<NOTICE
The ffmpeg program in this folder is FFmpeg $VERSION (https://ffmpeg.org),
licensed under the GNU Lesser General Public License, version 2.1 or later.
The licence text is in ffmpeg-LICENSE.txt.

It is a separate program. jamix runs it to record audio; jamix is not linked
with it. It is a small build made for jamix: audio input, plain PCM audio and
WAV files only.

Source code: $URL
  (sha256 $SHA256)
The same source archive is attached to every jamix release that includes
this program, at https://github.com/toolingdev/jamix/releases
It was not modified.

How it was built: packaging/build-ffmpeg.sh in the jamix repository, which runs
  configure ${COMMON[*]} $extra
NOTICE
ls -la "$out"
