# Setting up jamix (instructions for an AI agent)

A person has asked you to set up jamix for them. They are probably not technical. Do the steps yourself where you can, and tell them in plain words what you did. Ask them only for things you cannot find out.

jamix is one program. It needs no installer, no account and no other software.

## 1. Get the program

Download the file for their computer from the latest release at https://github.com/toolingdev/jamix/releases and unpack it into a folder that will stay put:

| Computer | File | Suggested folder |
|---|---|---|
| Windows | `jamix-windows.zip` | `C:\jamix` |
| Mac | `jamix-mac.zip` | `~/jamix-app` |
| Linux | `jamix-linux.tar.gz` (Intel/AMD) or `jamix-linux-arm64.tar.gz` (ARM, Raspberry Pi) | `~/jamix-app` |

Each download includes a small ffmpeg next to jamix for the listening tools. Keep the files together in one folder; jamix finds it there by itself. Do not install another ffmpeg for jamix, and do not remove one the person already has.

If there is no release for their computer, and Go 1.24 or newer is installed, build it: `go build -o jamix .` in a copy of the repository.

On a Mac, a downloaded program may be blocked the first time. If it is, tell the person: System Settings, Privacy & Security, "Open Anyway".

## 2. Run setup

```
jamix setup
```

It looks for the console on the network, checks the connection, saves the address, and adds jamix to Claude Desktop if that is installed. It starts in read-only mode. It prints what it did; read that output and act on it.

- **No console found:** ask the person to read the address from the console (WING: Setup, Network), then run `jamix setup --console <address>`.
- **Console found but changes are ignored later:** on the WING, Setup, Remote must allow OSC and "OSC read only" must be off.
- **Your own app is not Claude Desktop:** add an MCP server whose command is the full path to the jamix program, with no arguments. For Claude Code: `claude mcp add jamix -- <full path to jamix>`.

The person then has to restart the AI app so it loads jamix.

## 3. First use

After the restart, call the `status` tool, then the `playbook` tool, and follow the playbook. A good first answer for the person: which console you see, what is muted, and which channel is which.

Tell the person about the live analyzer too: running `jamix analyzer` in the jamix folder opens a page in their browser that shows the console's sound, stream loudness and room level. It is theirs to look at; you do not need it for your tools.

## Modes

jamix starts in **readonly**: you can look and listen, and nothing on the console can change. Leave it there until the person asks for changes.

| Mode | Command | Meaning |
|---|---|---|
| readonly | `jamix mode readonly` | Look and listen only |
| full | `jamix mode full` | You can change everything, including routing and scene recall. jamix refuses nothing, so the playbook's rules are yours to keep |

Changing the mode is the person's decision. Do not run `jamix mode` unless they asked you to in this conversation, tell them what the new mode allows before you do, and remind them the AI app must be restarted for it to take effect.

## What not to do

- Do not put the person's console address, names or recordings anywhere outside their computer.
- Do not move jamix after setup; the AI app remembers where it is. If it has to move, run `jamix setup` again from the new place.
