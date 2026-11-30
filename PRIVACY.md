# Arena Recorder privacy policy

Arena Recorder is a Windows app that runs on your own PC. Nobody who makes it runs a server, collects data, or can see your recordings, settings or accounts.

## What stays on your PC

- Your recordings, which OBS saves where you've told it to.
- Your settings, the app's log and its list of recordings, in `%APPDATA%\ArenaRecorder`.
- If you connect YouTube: the sign-in Google gives the app, stored in that same folder and encrypted so only your Windows account can read it.

Arena Recorder reads World of Warcraft's combat log on your PC to tell when arena matches start and end. It doesn't send the log anywhere.

## What it sends, and where

Only to services you choose to use, directly from your PC:

- **YouTube (Google)**, if you connect your channel: it uploads your recordings to that channel with the titles and privacy setting you choose, and finds or creates the playlist you name and adds videos to it. It reads your channel's name to show which account is connected. It uses Google's YouTube Data API with these permissions: upload videos (`youtube.upload`) and manage your YouTube account's playlists (`youtube`). It doesn't read, change or delete any other videos, comments or account details.
- **Discord**, if you paste a webhook: it posts each uploaded video's title and link to that channel.
- **GitHub**: once a day it checks this repository's releases for a new version, unless you turn that off.

Arena Recorder's use and transfer of information received from Google APIs adheres to the [Google API Services User Data Policy](https://developers.google.com/terms/api-services-user-data-policy), including the Limited Use requirements. Information from Google is only used to upload and organise your own videos on your own channel, and is never shared with anyone else.

## Removing access

Click **Disconnect** under Sharing in Arena Recorder's settings to delete the stored sign-in and revoke it with Google. You can also remove access at any time at [myaccount.google.com/permissions](https://myaccount.google.com/permissions). Deleting `%APPDATA%\ArenaRecorder` removes everything the app stored.

## Questions

Open an issue at [github.com/Cileb/arena-recorder/issues](https://github.com/Cileb/arena-recorder/issues).
