#!/bin/sh
# Builds the ffmpeg and ffprobe that ship inside the app, for Apple Silicon,
# from FFmpeg's official source.
#
# The build is LGPL: no GPL or non-free parts and no third-party libraries.
# It uses only what FFmpeg has built in plus macOS's VideoToolbox and
# AudioToolbox, which is all DJI Preview needs (H.264/HEVC/AAC decoding,
# the videotoolbox encoders, JPEG thumbnails, scaling).
#
#   scripts/build-ffmpeg.sh            # FFmpeg 9.1
#   FFMPEG_VERSION=9.0.3 scripts/build-ffmpeg.sh
#
# Output: resources/darwin-arm64/bin/{ffmpeg,ffprobe}, which `mygo build`
# copies into DJI Preview.app/Contents/Resources/bin, and the licenses in
# resources/licenses/ffmpeg. The source archive stays in .ffmpeg-build; a
# release must offer it next to the app.
set -eu

VERSION=${FFMPEG_VERSION:-9.1}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$ROOT/.ffmpeg-build
OUT=$ROOT/resources/darwin-arm64/bin
LICENSES=$ROOT/resources/licenses/ffmpeg
MIN_MACOS=12.0

mkdir -p "$WORK" "$OUT" "$LICENSES"
cd "$WORK"
TARBALL=ffmpeg-$VERSION.tar.xz
if [ ! -f "$TARBALL" ]; then
	curl -fL --proto '=https' -o "$TARBALL.part" "https://ffmpeg.org/releases/$TARBALL"
	mv "$TARBALL.part" "$TARBALL"
fi
rm -rf "ffmpeg-$VERSION"
tar xf "$TARBALL"
cd "ffmpeg-$VERSION"

./configure \
	--arch=arm64 --cc=clang \
	--extra-cflags="-mmacosx-version-min=$MIN_MACOS" \
	--extra-ldflags="-mmacosx-version-min=$MIN_MACOS" \
	--disable-autodetect \
	--enable-videotoolbox --enable-audiotoolbox --enable-zlib \
	--enable-pthreads \
	--disable-ffplay --disable-doc --disable-debug --disable-network \
	--disable-indevs --disable-outdevs
make -j"$(sysctl -n hw.ncpu)"

install -m 755 ffmpeg ffprobe "$OUT/"
cp LICENSE.md COPYING.LGPLv2.1 "$LICENSES/"
printf 'FFmpeg %s, built by scripts/build-ffmpeg.sh from\nhttps://ffmpeg.org/releases/%s\n\nconfigure %s\n' \
	"$VERSION" "$TARBALL" "$(sed -n 's/^#define FFMPEG_CONFIGURATION "\(.*\)"$/\1/p' config.h)" >"$LICENSES/SOURCE.txt"

# Only system libraries may be linked.
for bin in "$OUT/ffmpeg" "$OUT/ffprobe"; do
	if otool -L "$bin" | tail -n +2 | grep -v -e '/usr/lib/' -e '/System/Library/'; then
		echo "error: $bin links a library macOS does not have" >&2
		exit 1
	fi
done
"$OUT/ffmpeg" -hide_banner -version | head -1
