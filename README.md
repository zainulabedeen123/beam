# Beam — instant file transfer between your own computers

Beam runs quietly in the background on each of your computers. They find each
other on your network by themselves and stay connected. There's no "searching
for devices" and nothing to accept, so you can send files with one action.

## Setup (once per computer, about 1 minute in total)

### 1. Main Windows PC
Download **`BeamSetup-<version>.exe`** from the [latest release](https://github.com/zainulabedeen123/beam/releases/latest)
and run it. No admin rights are needed to install.
- Windows SmartScreen may say "Windows protected your PC" because the installer isn't code-signed:
  click **More info → Run anyway**.
- During setup Windows shows one admin (UAC) prompt. Click **Yes**: this adds a firewall rule so your other
  computers can reach this one. The rule only allows devices on your local network.
- The Beam window opens in your browser. Beam now starts automatically every time you log in.

### 2. MacBook and MSI laptop
In the Beam window on the PC, the section **"No other computers yet"** shows two commands.
- **MacBook:** open *Terminal* and paste the `curl … | sh` command.
- **MSI laptop:** open *PowerShell* and paste the `irm … | iex` command (click Yes on the UAC prompt).

Each command downloads Beam from your PC, installs it, and **pairs it with your PC
automatically**, so you don't type any codes. The command is valid for 20 minutes. You can
create a new one any time under *Settings → Add another computer*.

On the Mac: if macOS asks *"Allow Beam to find devices on your local network?"*, click **Allow**.

## Sending files

| Where you are | How to send |
|---|---|
| Windows Explorer | Right-click files/folders → **Send to → Beam - MacBook** (on Windows 11: *Show more options* → Send to) |
| Beam window (any computer) | Drag files or folders onto a computer card, or click **Send files / Send folder** |
| Beam window, only one other computer online | Drop files **anywhere** in the window |
| Terminal / PowerShell | `beam send --to MacBook file1 folder2` |

Received files land in **Downloads/Beam**, which you can change in Settings. Folder structure is kept.
A file never overwrites an existing one: a second copy becomes `name (1).ext`. Half-received
files are stored as `.beampart` and are removed if a transfer fails or is cancelled. You get a
system notification when something arrives.

Open the Beam window: Start menu → **Beam** (Windows), or `~/Applications/Beam.app` (Mac).

## Speed
Beam sends raw file data over plain TCP with no compression or re-encoding, up to 4 files in
parallel. On one machine it moved 1 GB in under a second (about 1 GB/s), so your network is the
only limit:
- Wired gigabit Ethernet: ~110 MB/s (a 10 GB project takes about 1.5 minutes)
- Wi-Fi 6 / 6E, close to the router: ~60–150 MB/s
- Older Wi-Fi: 10–40 MB/s

For big projects, plug at least one of the two computers in with a cable.

## How it stays connected
- Every 2 seconds each computer announces itself on every network adapter (UDP broadcast, port 47801).
- It also checks the last known address of each paired computer directly. This works even if the router filters broadcasts.
- If a paired computer goes missing, for example after its IP address changed, Beam scans the local network for it.
- Transfers that stall (laptop lid closed, Wi-Fi dropped) fail cleanly after 60 seconds instead of hanging.

## Security
All your computers share a secret pairing code (shown in Settings). Every message is signed with
it (HMAC-SHA256), so other devices on the network can't send you files or see your transfers. The
Beam window and its controls only work from the computer itself. File data is **not encrypted**
on the wire (this keeps it at full speed). That's fine on your home network, but don't use it on
public Wi-Fi.

## Troubleshooting
- **A computer shows "Offline"**: make sure it's awake and on the same network. On Windows, check that
  `beam.exe` is running (Task Manager). If routers or VPNs block discovery, use
  *Settings → Connect by IP address*.
- **Found but "not paired"**: on that computer open *Settings → Join* and enter the code from another one.
- **Logs**: `%APPDATA%\Beam\beam.log` (Windows), `~/Library/Application Support/Beam/beam.log` (Mac).
- **Uninstall**: Windows: *Settings → Apps → Installed apps → Beam → Uninstall* (or
  `%LOCALAPPDATA%\Beam\beam.exe uninstall`). Mac: `beam uninstall`.

## Building from source
Needs Go 1.22+. Run `.\build.ps1` to build `dist\beam.exe`, `dist\beam-mac-arm64` (Apple Silicon)
and `dist\beam-mac-amd64` (Intel Mac). There are no third-party dependencies.
If [Inno Setup 6](https://jrsoftware.org/isinfo.php) is installed (`winget install JRSoftware.InnoSetup`),
it also builds the Windows installer `dist\BeamSetup-<version>.exe` from `installer\beam.iss`.
The icon is drawn by `go run ./tools/mkicon installer/beam.ico`.

Tests: `.\test\e2e.ps1 -Exe <full path to dist\beam.exe>` runs two agents on this PC and checks
pairing, transfers, cancel and reconnect.

Ports used: TCP 47800 (transfers + window), UDP 47801 (discovery).
