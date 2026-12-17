**New in 0.2.0**

- `tempo`: beats per minute of a recording and the length of one beat, for setting a delay effect. It says when it is only a guess.
- `meters`: the console's own meters for a few seconds (input and output level, gate and compressor activity). Works without the USB cable.
- `record` can capture two to four inputs at the same moment, so their levels can be compared directly.
- A recording of an idle input now reads as silent, with a note saying what to check.
- `measure` now waits for a recording that is still being written.

**Get started:** download the file for your computer, unpack it, and double-click `jamix` (or run `jamix setup`). See the README.

- Windows: `jamix-windows.zip`
- Mac (Apple Silicon and Intel): `jamix-mac.zip`. Not signed with an Apple developer account, so macOS will ask you to allow it the first time.
- Linux: `jamix-linux.tar.gz` (Intel/AMD) or `jamix-linux-arm64.tar.gz` (Raspberry Pi and other ARM)

Every download includes a small ffmpeg for the listening tools, so there is nothing else to install. It is FFmpeg under the LGPL 2.1; its licence and notice are in the download, and its source is attached below.

Early software: built from one full-size WING on firmware 3.1.2. Reading, console copies and recording have run on that console; changes, scene recall and `meters` have only run against a simulated console. Start in read-only mode.
