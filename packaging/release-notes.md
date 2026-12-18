**New in 0.3.0: the live analyzer**

Run `jamix analyzer` and a page opens in your browser showing the sound coming down the console's USB cable. No AI needed for this part.

- Spectrum of every source together, coloured by who is making the sound, and one source at a time with a waterfall.
- Stream loudness (LUFS) with optional plain-language guides for YouTube's target.
- Room level with your own "sounds right" marks, one for speech and one for music.
- Patch cards named from your console: in full mode, drag a channel or a mix onto a USB channel to listen to it. Cards start locked, every change is logged, and one button puts everything back.
- `jamix analyzer --demo` shows it with test tones and nothing plugged in.

The analyzer's sound and patching have been run with test tones and a simulated console only, not yet on a real one. Try it in an empty room first.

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

Early software: built from one full-size WING on firmware 3.1.2. Reading, console copies and recording have run on that console; changes, scene recall, `meters` and the analyzer's sound and patching have only run against a simulated console. Start in read-only mode.
