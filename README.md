# Arena Recorder

A small Windows tray app that starts OBS recording when an arena match begins and stops it when the match ends. It also starts OBS for you, hidden in the tray, when WoW starts, and closes it when WoW closes, so you never have to open OBS yourself. It reads WoW's combat log file and controls OBS through OBS's built-in WebSocket server. It never touches the game itself.

Needs Windows 10 or 11 and [OBS Studio](https://obsproject.com).

## Setup (once)

1. **Download `ArenaRecorder.exe`** from the [latest release](https://github.com/cileb/arena-recorder/releases/latest) and **put it somewhere permanent**, for example `D:\Apps\Arena Recorder\`. Not your Downloads folder, because "Start with Windows" remembers where it is.
2. **Turn on combat logging in WoW.** Type `/combatlog` each time you start WoW. Skip this if an addon or another app already does it for you.
3. **Close OBS if it's open, then run `ArenaRecorder.exe`.**
   - Windows SmartScreen will warn you the first time because the app isn't code-signed. Click *More info → Run anyway*. (Or before running it: right-click the exe → Properties → tick *Unblock* → OK.)
   - A dot appears in the system tray. If you don't see it, click the **^** arrow next to the clock. You can drag the dot out onto the taskbar to keep it visible.
   - While OBS is closed, Arena Recorder turns on OBS's WebSocket server and reads its password from OBS's own settings. There's nothing to copy or paste.
4. **Check the Settings window.** It opens the first time you run it (later: right-click the dot → **Settings…**). If it says it can't find WoW's Logs folder, untick *Find it automatically* and paste the folder in.
5. *(Optional)* Right-click → tick **Start with Windows**.

## The dot

| Color | Meaning |
|---|---|
| Green | Ready: watching for arena matches (OBS starts when WoW does) |
| Red | Recording a match (hover to see which, and for how long) |
| Amber | Paused: matches won't be recorded |
| Gray | Starting OBS, or something needs attention: WoW isn't writing a combat log, OBS's scene doesn't show WoW, OBS couldn't be found or connected to, or WoW's Logs folder wasn't found. Hover over it to see which, or open Settings: the **Setup check** at the top lists what's working and what isn't |

## Right-click menu

- **Pause auto-recording**: skip matches for a while, for example while you're just practicing.
- **Show notifications**: pop-ups when a recording starts and when it's saved.
- **Start with Windows**: runs it hidden in the tray when you log in.
- **Start OBS automatically (with WoW)**: OBS starts hidden in the tray when WoW starts. Turn off if you'd rather open OBS yourself.
- **Close OBS when WoW closes**: also closes it when you quit Arena Recorder. It only closes an OBS that Arena Recorder started, never one you opened yourself, and never while it's recording.
- **Open recordings folder**: your OBS recording folder.
- **Settings…**: opens the settings window. Changes apply as soon as you click **Save** (or press Ctrl+S).
- **View log**: what it's been doing, useful if something didn't record.
- **Check for updates** / **Update to version…**: appears when this copy can update itself.
- **Quit**: if a match is being recorded, the recording is stopped and saved first.

## What it does

- **OBS:** starts hidden in the tray when WoW starts, and closes when WoW closes. If WoW crashes or closes mid-match, the recording is stopped and saved first. If OBS is already open when WoW starts, it uses that one and leaves it open afterwards. If it can't find OBS, choose *Custom location* under OBS in Settings and point it at the folder OBS is installed in.
- **OBS connection:** Arena Recorder turns on OBS's WebSocket server and uses the password from OBS's own settings. It only changes those settings while OBS is closed, because OBS reads them when it starts. If OBS was already open with the server off, the dot says so: close OBS and it's set up before OBS next starts. To enter the password yourself instead, turn off *Set up the OBS connection for me* in Settings.

- **Starts** at zone-in, so the prep phase is included, and **stops** 5 seconds after the match ends, so the scoreboard is in the recording.
- **Solo Shuffle** is one recording for all six rounds, and always counts as rated.
- **Leaving early** stops the recording straight away.
- **Your own recordings:** if you already started recording in OBS yourself, it leaves that alone.
- **File names:** 2v2 and 3v3 recordings are named with the matchup and result, your team first, like `2026-11-28_14-28-02_3v3_RMP vs Cupid_loss.mp4`. Comps without a well-known name are listed by spec, healer last, e.g. `RMP vs DH Hunter Disc`. Solo Shuffle teams change every round, so those are named `…_Rated-Solo-Shuffle.mp4`. You can add your own comp names, or rename the built-in ones, under **Comp names** in Settings. Files go in your normal OBS recording folder.
- **Combat logging:** WoW only writes a combat log after you type `/combatlog`, and you have to do it again each time WoW starts (unless an addon does it). If WoW has been running for 5 minutes without one, Arena Recorder tells you.
- **OBS scene:** when it connects to OBS, it checks that the current scene actually shows WoW. If not, the Setup check in Settings can add an "Arena Recorder" scene with a Game Capture of the WoW window and switch OBS to it. Your other scenes aren't changed.
- **Cleanup (off until you turn it on):** under Recording in Settings, it can delete recordings older than a number of days, keep the total under a size, or both, oldest first, optionally never deleting wins. It only ever deletes recordings it saved itself (including ones from earlier versions, recognised by their names), never other files. Deleted recordings don't go to the Recycle Bin. Settings shows how many would be deleted before you save.
- **Low space warning:** when a recording starts, it warns if the drive has less than 10 GB free (you can change this).
- **Updates:** copies set up for updates check once a day and tell you when a new version is out. Nothing is installed until you choose to. The download is checked against its published checksum, and it's never installed during a match. OBS stays open while it restarts.
- **Where its files live:** settings, the log and the list of saved recordings are in `%APPDATA%\ArenaRecorder`.

## Sharing matches with your team

Arena Recorder can upload each recording to your YouTube channel (unlisted by default, so only people with the link can watch) and post the link in a Discord channel. Turn it on under **Sharing** in Settings.

- **Connecting YouTube (once, about 10 minutes):** uploads go through your own free Google Cloud project, so no one else is involved. Settings walks you through it: create a project, enable the YouTube Data API v3, set up the Google Auth Platform (audience *External*, then **Publish app**), create a *Desktop app* client, and paste its client ID and secret into Settings. When you connect, Google warns that it *hasn't verified this app*. That's expected for your own project: click **Advanced → Go to Arena Recorder**.
- **Publish the app:** in the Google Auth Platform, under Audience, click **Publish app**. Projects left in *Testing* stop working after 7 days.
- **What gets uploaded:** choose the brackets (and whether skirmishes go up too), who can watch, a playlist, and how titles look, e.g. `3v3 · RMP vs Cupid · Win · Nov 28, 2026`. Any recording can also be uploaded by hand from the list in Settings.
- **It won't lag your games:** uploads pause while you're in a match and carry on afterwards. You can also make them wait until WoW is closed, or cap the upload speed. Interrupted uploads continue where they stopped, even after a restart.
- **Limits:** YouTube allows 100 uploads a day through the API. If that's reached, uploads continue after midnight Pacific time. Videos longer than 15 minutes (Solo Shuffle, usually) need a [verified YouTube account](https://www.youtube.com/verify).
- **Discord:** paste a channel webhook (channel settings → Integrations → Webhooks → New Webhook → Copy Webhook URL) and each upload's link is posted there.
- **Cleanup** never deletes a recording that's still waiting to upload.
- See the [privacy policy](PRIVACY.md) for exactly what's stored and sent.
- Your YouTube sign-in is stored encrypted for your Windows account in `%APPDATA%\ArenaRecorder`. **Disconnect** in Settings removes it and revokes it with Google.

## Uninstall

Untick *Start with Windows*, quit it, then delete the exe and the `%APPDATA%\ArenaRecorder` folder.

## Building it yourself

Arena Recorder is plain Go with no dependencies outside the standard library.

```sh
go test ./...
./build.sh 1.2.3 cileb/arena-recorder   # writes dist/ArenaRecorder.exe and its .sha256
```

The second argument is the GitHub repository it checks for updates. Leave it out to build a copy that never checks.

## Releases

The [release workflow](.github/workflows/release.yml) runs the tests, builds `ArenaRecorder.exe` with the version you give it, and publishes a GitHub release with the exe and `ArenaRecorder.exe.sha256` attached. Start it from **Actions → Release → Run workflow** and type the version (like `1.2.3`), or push a tag like `v1.2.3`. The release notes come from `release-notes/v1.2.3.md` if that file exists. Installed copies find the new release within a day and offer to install it.
