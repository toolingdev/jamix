# jamix

Let your AI agent help you run sound on a Behringer WING.

jamix is a small program that sits between an AI agent (Claude, or anything else that speaks [MCP](https://modelcontextprotocol.io)) and your console. With it the agent can:

- **See the console**: every setting, which channel is whose, what is muted.
- **Listen**: record a few seconds from the console's USB audio or your stream output and measure level, loudness and tone.
- **Make small, checked changes**: every change is read back from the console and written to a log with the old value.
- **Keep a record**: save a copy of the whole console, compare two copies, and build snapshot files from a copy.

It was built at a small church, for volunteers who are not audio engineers. You say what you hear ("the pastor sounds thin on the stream"), the agent finds the cause and fixes it, and tells you what it did in plain words.

> **Status: early (0.3.0).** It was built from one console, a full-size WING on firmware 3.1.2. On that console, reading, console copies and recording have been run; making changes, scene recall, the `meters` tool and the live analyzer's sound and patching have only been run against a simulated console and test tones so far. Start in read-only mode, try it at a rehearsal, and do not rely on it in a live service until you have seen it behave on your console. Not affiliated with Behringer or Music Tribe.

## Safety first

You choose the mode. jamix has no tool that lets the agent change it.

| Mode | What the agent can do | Use it |
|---|---|---|
| `readonly` (default) | Look, listen, advise. Nothing on the console changes. | First time, and any time you just want advice |
| `full` | Everything the console lets a remote change: levels, EQ, effects, routing, scene recall. Nothing is refused. | When you want it to make changes |

In full mode jamix does not hold the agent back, so the care comes from the playbook it reads and from you: with people in the room, ask for small steps and say no to routing changes and scene recalls. Every change is read back from the console and goes into `changes.log` with the old value, so anything can be put back.

The agent also gets a [playbook](PLAYBOOK.md): check mutes first, fix the stream with stream-only controls, never change routing on a live microphone, don't EQ a voice toward a flat line, and so on. It is worth reading yourself.

## What you need

- A Behringer WING on the same network as your computer. Tested on the full-size WING; the Compact and Rack use the same protocol but are untested.
- A computer at the sound desk: Windows, Mac or Linux.
- An AI app that supports MCP servers (for example Claude Desktop or Claude Code).
- For the listening tools: the console's USB cable plugged into the computer. Every download brings its own small [ffmpeg](https://ffmpeg.org) for recording, so there is nothing else to install. If you already have ffmpeg, yours is left alone.

## Getting started

### The easy way: let your AI do it

If your AI app can run commands on your computer (Claude Code, for example), tell it:

> Set up jamix for me. The instructions are at https://github.com/toolingdev/jamix/blob/main/INSTALL.md

It downloads jamix, finds your console and connects itself. You restart the app when it asks.

### By hand

1. **Download** the file for your computer from the [releases page](https://github.com/toolingdev/jamix/releases) and unpack it into a folder you will keep, for example `C:\jamix`.
2. **Double-click `jamix`.** A window opens, finds your console, and adds jamix to Claude Desktop. If it cannot find the console, it asks for the address: on the WING, press Setup, then Network.
3. **Quit your AI app and open it again.**
4. **Ask it:** "Use jamix. Read the playbook, then tell me what is muted and which channel is which."

jamix starts in read-only mode, so nothing on your console can change until you say so.

### Letting it make changes

Open a terminal (on Windows: PowerShell) in the jamix folder, run this, then restart your AI app:

```
jamix mode full
```

To go back to looking only:

```
jamix mode readonly
```

On the console, Setup, Remote must allow OSC, and "OSC read only" must be off for changes to work. jamix tells you if the console is ignoring it.

### The live analyzer

jamix also has a page you look at yourself, with no AI involved. Open a terminal in the jamix folder and run:

```
jamix analyzer
```

It opens in your browser (dark, works with no internet) and shows the sound coming down the console's USB cable:

- **All sources together:** how loud each part of the range is, coloured by who is making it, so you can see two sources piling up.
- **One source at a time:** its level, its tone, and a waterfall; lay a second source over it to compare.
- **Stream loudness:** LUFS for the mix you send to your stream, with optional guides that say in plain words whether it is quiet, on target or louder than needed for YouTube, and by how much.
- **Room level:** the signal sent to the room speakers. There is no universal right number for a room, so you press "This sounds right" when it does, once for speech and once for music, and afterwards the page shows whether you are above or below your own mark.
- **Patch:** one card per USB channel, named with the names on your console. In full mode you can drag a channel or a mix onto a card to listen to something else.

About the patch cards:

- Dropping a source on a card only changes which signal the console copies down the USB cable to that channel. It does not change what the room or any mix hears.
- Every card starts locked. Unlock only USB channels nothing else uses: if your streaming or recording software takes its sound from a USB channel, leave that one locked.
- In read-only mode the cards show what each channel carries and nothing can be changed.
- Every change goes in `changes.log`, and "Put back how it was" restores what the channels carried when the analyzer started.

The page is only offered to the computer jamix runs on (`127.0.0.1`), because it carries live sound from the room. To try it with nothing plugged in: `jamix analyzer --demo`.

### Building it yourself

Go 1.24 or newer, no other dependencies: `go build -o jamix .`, then `jamix setup`.

## Tools the agent gets

| Tool | What it does |
|---|---|
| `playbook` | The rules of thumb for acting as a careful sound person |
| `status`, `discover` | Which console, which mode, whether the console is locked |
| `strips` | Names, mutes and faders at a glance |
| `get`, `list`, `find` | Read settings, browse the tree, search by path or channel name |
| `copy_console`, `diff`, `files` | Save the whole console; see what changed |
| `set`, `apply`, `mute` | Checked changes with read-back |
| `change_log` | What was changed, when, from what |
| `audio_devices`, `record`, `measure`, `compare` | Hear and measure: level, loudness (LUFS), clipping and tone. `record` can take several inputs at the same moment |
| `tempo` | Tempo of a recording and the length of one beat, for setting a delay |
| `meters` | The console's own meters for a few seconds: input and output level, gate and compressor activity |
| `build_snapshot` | Write a snapshot file from a console copy (it never loads one) |
| `recall` | Recall a scene from the open show (full mode only) |

## Files

Everything jamix keeps is in one folder (default `~/jamix`, change with `--dir`):

```
copies/       console copies (JSON)
recordings/   WAV files from the record tool
snapshots/    snapshot files it built, and the "frame" you give it
changes.log   every change and refusal
settings.json the console address and mode that setup saved
analyzer.json what you chose on the analyzer page (which USB channels, which are unlocked)
```

To build snapshots, first save any snapshot from your own console (WING Edit: Library, Save) and put the `.snap` file in `snapshots/`. jamix uses it as the frame so the file matches your console and firmware.

## What it does not do

- It cannot hear the room. Room level is your call, by ear.
- The agent's `meters` tool gives levels for a few seconds. For a continuous display, use the analyzer page.
- The analyzer shows the signal sent to the room, not the volume in the seats.
- No other consoles yet (X32, M32).
- It does not mix on its own. It works with a person at the desk.

## How it talks to the console

OSC over UDP port 2223, as described in Behringer's public "WING Remote Protocols" document. Discovery uses UDP 2222. Nothing is sent anywhere else; jamix makes no internet connections.

## Development

```
go test ./...
```

The tests run against a fake console built from the protocol document, so no hardware is needed.

## License

Apache-2.0. "Behringer" and "WING" are trademarks of their owner, used here only to say what jamix works with.

## The ffmpeg in the downloads

The downloads include a small build of [FFmpeg](https://ffmpeg.org), which jamix runs as a separate program to record audio. It is licensed under the LGPL 2.1 or later; its licence and a notice saying exactly how it was built are next to it in the download, and its source is attached to each release. `packaging/build-ffmpeg.sh` builds it, and the release build checks it against everything jamix asks of it.
