# Beam — instant file transfer between your own computers

Beam is a small app that runs in the background on each of your computers (a lightning bolt
next to the clock on Windows, in the menu bar on Mac). Your computers find each other by
themselves and stay connected, so sending files takes one action.

## Setup (once per computer)

### Windows (main PC, laptop)
Download **`BeamSetup-<version>.exe`** from the [latest release](https://github.com/zainulabedeen123/beam/releases/latest) and run it.
- SmartScreen may say "Windows protected your PC" because the installer isn't code-signed:
  click **More info → Run anyway**.
- Click **Yes** on the admin prompt. Setup installs Beam to Program Files and allows it through
  Windows Firewall (for every network type, including Wi-Fi marked "Public"). It also removes any old
  "blocked" rule for Beam and replaces Beam 1.0.x, keeping your settings.
- The Beam window opens. Beam now starts automatically every time you log in.

### Mac
Open **Terminal** and paste:
```sh
curl -fsSL https://github.com/zainulabedeen123/beam/releases/latest/download/install-mac.sh | sh
```
Beam appears in the menu bar and starts at login. If macOS asks *"Allow Beam to find devices on your
local network?"*, click **Allow**. (You can also download `Beam-mac.zip` from the release and open it. In that case
macOS will block the unsigned app once: open *System Settings → Privacy & Security* and click **Open Anyway**.)

### Pair them
Open Beam on each computer. Every computer running Beam shows up under **Your computers**:
click **Pair**, check that both screens show the same 6-digit code, and click **Accept** on the
other computer. You only do this once. Paired computers stay connected, and a computer you pair
later joins the whole group.

## When computers can't see each other: Tailscale
Many Wi-Fi networks (apartment buildings, offices, hotels, guest and some mesh networks) block
devices from talking to each other ("client isolation"). Then Beam can't find your other computers on
the network. Beam has [Tailscale](https://tailscale.com) built in for this:

1. In the Beam window, click **Install Tailscale** (Windows installs it for you; on Mac the download page opens).
2. Click **Sign in** and use the **same account on every computer** (Google, Microsoft, GitHub or Apple).

That's it. Beam finds your computers through Tailscale automatically and uses a direct connection when
possible, also away from home. When two computers are on the same open network Beam still uses the
faster local connection.

## Sending files

| Where you are | How to send |
|---|---|
| Beam window (any computer) | Drop files or folders **anywhere** in the window, pick the computer, and sending starts at once (with only one other computer, there is nothing to pick) |
| Beam window, straight to one computer | Drop onto that computer's card, or click **Send files / Send folder** on it |

Whole folders keep their structure, including empty subfolders. The window lists what is running and the last 3 finished transfers; **History** keeps everything (up to 1,000 transfers, searchable, kept across restarts and updates).
| Windows Explorer | Right-click → **Send to → Beam - MacBook** (Windows 11: *Show more options* → Send to) |
| Terminal / PowerShell | `beam send --to MacBook file1 folder2` |

### Text and links
Type or paste in **Share text or a link** in the Beam window (Ctrl+V anywhere in the window fills it in)
and click **Send**. It arrives on the other computer's clipboard, ready to paste, with a notification, and is
listed in its window with **Copy** and, for links, **Open**. You can also click **Send clipboard text** in the
tray / menu-bar menu, or run `beam text "some text"`. Turn off the automatic clipboard copy in Settings.

Received files land in **Downloads/Beam** (you can change this in Settings), with folder structure kept.
A file never overwrites an existing one: a second copy becomes `name (1).ext`. You get a notification when
something arrives.

## Speed
Beam sends raw file data over plain TCP, 4 files in parallel. On one machine it moves about 1 GB/s, so
your network is the limit: wired gigabit ~110 MB/s, good Wi-Fi 6 ~60–150 MB/s, older Wi-Fi 10–40 MB/s.
Through Tailscale expect somewhat less (it encrypts), and much less if Tailscale has to relay the connection.

## How it stays connected
- Every 2 seconds each computer announces itself on every network adapter (UDP broadcast and multicast).
- It checks the last known address of each paired computer directly (works when a router filters broadcasts).
- When a paired computer is missing, and right after this computer's network changes, Beam scans the local network.
- With Tailscale it also contacts every online device on your Tailscale account.
- If a computer was switched off while the group changed, it's moved to the new group when it comes back.
- Each computer remembers the last few addresses of its partners (home Wi-Fi, office, Tailscale) and tries
  them all, so switching networks reconnects within seconds.
- Beam keeps running in the background: closing the window doesn't stop it, and if it ever crashes it
  restarts by itself (Windows: a small supervisor; Mac: launchd). Only **Quit Beam** stops it, until the next login.
- The installed version is shown in the title bar and next to the Beam logo.

## Updates
From 1.3.0 Beam updates itself on every computer. It looks for a new release shortly after it
starts, each time you open its window, every few hours, and as soon as one of your other computers
reports a newer version. It downloads the update, waits until no transfer is running, swaps its files and
restarts (the window reopens if it was open). You see "Beam updated itself from … to …" in the window.
Settings → **Updates** has *Check now* and a switch to install updates only when you choose.

Updates are signed: each release has `beam-update.json` (version and SHA-256 of `beam.exe` and
`Beam-mac.zip`) and `beam-update.json.sig`, an Ed25519 signature made with the release key. Beam installs
only a newer version whose manifest carries a valid signature and whose download matches the hash.
Computers on 1.2.0 or older need the 1.3.0 installer once.

## Security
Paired computers share a secret group key. Pairing exchanges it with an X25519 key exchange, confirmed
by the 6-digit code you compare on both screens. Every message is signed with the key (HMAC-SHA256),
so other devices can't send you files or see your transfers, and the Beam window only works on the
computer itself. On the local network file data is **not encrypted** (to keep full speed). Through Tailscale
everything is encrypted by Tailscale.

## Troubleshooting
- **Yellow firewall banner**: click **Fix it** and then **Yes** on the Windows prompt.
- **A computer never shows up**: your Wi-Fi probably keeps devices apart. Use Tailscale (see above).
- **Logs**: `%APPDATA%\Beam\beam.log` (Windows), `~/Library/Application Support/Beam/beam.log` (Mac).
- **Uninstall**: Windows: *Settings → Apps → Beam → Uninstall*. Mac: `~/Applications/Beam.app/Contents/MacOS/beam uninstall`.

## Building from source
Needs Go 1.22+. `.\build.ps1` builds `dist\beam.exe` and the plain Mac agents and, with
[Inno Setup 6](https://jrsoftware.org/isinfo.php), the installer `dist\BeamSetup-<version>.exe`.
The Mac app (`Beam-mac.zip`: Swift menu-bar app `mac/BeamApp.swift` plus the Go agent, universal) is built
on GitHub's Mac machines by `.github/workflows/mac.yml`; put it in `dist\` before building the installer.

Releases are signed for automatic updates with the key in `%USERPROFILE%\.beam-release\signing.key`
(or `$env:BEAM_SIGNING_KEY`): `build.ps1` writes `dist\beam-update.json` and `.sig`; upload both with the
release. Keep that key private and backed up: installed copies accept updates only when signed with it.
New key: `go run ./tools/release keygen <file>` (then put its public key in `update.go`).

Tests: `.\test\e2e.ps1 -Exe <full path to dist\beam.exe>` runs three agents on this PC and checks
pairing (decline and accept), transfers, cancel, reconnect and moving an offline computer to a new group.
`.\test\update-e2e.ps1` checks automatic updates (bad signature and tampered download refused, the
switch, install and restart); the Mac workflow runs the same check for Beam.app.

Ports: TCP 47800 (transfers + window), UDP 47801 (discovery), UDP 47802 (multicast discovery).
