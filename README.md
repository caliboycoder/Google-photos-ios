# Google Photos Backup for iOS

[English](README.md) · [日本語](README.ja.md)

**Google Photos Backup** is a tweak and injection library for the official iOS Google Photos app that spoofs your device as a Google Pixel, enabling original-quality unlimited cloud backups and custom upload workflows. It integrates an optimized iOS port of the Go core from [xob0t/gotohp](https://github.com/xob0t/gotohp).

It runs inside the Google Photos app without a jailbreak (Sideloading, TrollStore and LiveContainer).

> [!NOTE]
> **This fork** ([caliboycoder/Google-photos-ios](https://github.com/caliboycoder/Google-photos-ios)) is built and tested for **LiveContainer**. Its [releases](https://github.com/caliboycoder/Google-photos-ios/releases) contain `GooglePhotosBackup.dylib`, which updates itself from Pixel settings > Updates > **Check for updates**.

---

## 🌟 Key Features

- **Pixel Spoofing Uploads**:
  - **Original Quality (Unlimited)**: Spoofs a Pixel XL (Pixel 1) to upload photos and videos in full original quality without consuming Google account storage quota.
  - **Storage Saver**: Spoofs a Pixel 2 for unlimited uploads in Storage Saver quality.
  - **Account Storage**: Spoofs a Pixel 8 for original quality using standard account quota.
- **Native Backup Routing**:
  - Intercepts Google Photos' standard manual and automatic backup triggers and routes them through the Pixel queue.
  - Back up your library simply by using the Google Photos app normally.
- **Automatic Account Detection**:
  - Automatically detects the signed-in Google account and acquires OAuth tokens via Google Photos' existing SSO framework.
  - No need to extract or paste tokens manually.
- **Bulk Album Import**:
  - Imports entire albums directly with batch processing, and **Choose photos and videos** selects any number of items from the whole library (no 100-item limit).
  - The queue limit applies only to unfinished jobs, preserving completion history and deduplication across libraries of 10,000+ items.
- **Full Fidelity & Live Photo Support**:
  - Exports the current full-size PhotoKit rendition without additional re-encoding, preserving edits, portrait effects, and camera crops.
  - Uploads both the edited JPEG/HEIC and original RAW for RAW+JPEG assets, uploads RAW-only (ProRAW) assets with their rendered image, and pairs the matching still and video components of **Live Photos**.
- **Native UI Integration**:
  - Integrates the "Pixel settings" menu directly into the Google Photos profile sheet.
  - Optional banner to display the authentic Google Pixel "Unlimited storage" badge.
- **Multilingual Support**:
  - Fully localized in English and Japanese (includes embedded Simplified Chinese and Vietnamese catalogs).

---

## 🆕 What's New in This Fork

This project is based on [tqmane/gunshot](https://github.com/tqmane/gunshot) and adds the following. Download: [latest release](https://github.com/caliboycoder/Google-photos-ios/releases/latest) (`GooglePhotosBackup.dylib`).

### New features

| Feature | Where | Notes |
| :--- | :--- | :--- |
| Check for updates | Pixel settings > Updates | Reads the [latest release](https://github.com/caliboycoder/Google-photos-ios/releases/latest) of this fork, verifies size and SHA-256, and replaces the installed dylib in LiveContainer's Tweaks folder. Close and reopen Google Photos to apply. Shows "Up to date" when there is nothing new. Copies injected into an IPA open the release page instead. Test builds also check the latest release, so they move on to it after a merge. |
| Upload from Files | Uploads > Choose from Files | Photos and videos from the Files app, including whole folders (searched recursively). |
| Not backed up | Settings > Library | Lists items with no Pixel upload. **Check with Google** looks up each item's exact file fingerprint in your library without uploading anything. |
| Not uploaded by Pixel | Settings > Library | Items Check with Google found in Google Photos that Pixel did not upload, for example ones from Google Photos' own backup that may use account storage. **Check N new items with Google** finds new ones directly; Not backed up marks unchecked items "not checked with Google yet". Select items to upload them with Pixel, check them again with Google (items deleted on photos.google.com move to Not backed up) or share a list of their dates and file names. Google keeps one item per identical file, so delete the old copy and empty the Trash before uploading again. |
| Free up space | Settings > Library | Lists only items with proof of a full-quality copy (an exact Pixel upload not edited since, or a Check with Google match). **Check N more with Google** confirms older Pixel uploads. Favorites are kept by default; deletion goes through the iOS prompt to Recently Deleted. |
| Duplicate photos | Settings > Library | Finds near-identical photos taken within two minutes of each other, on the device (Vision feature prints). |
| Problems | Settings > Queue management | Failed and retrying uploads with the reason, Retry and Remove. |
| Time left for uploads | Status row (Uploads and Pixel settings) | Items and data still to upload, and "About … remaining at … Mbps", measured from the last 30 minutes of uploads (including preparing and committing each item). |
| Upload speed in history | Upload history | Each upload shows its transfer time, speed (Mbps) and how many times it restarted. |
| Photo details | Share sheet | Camera, lens, exposure, colour, location, codec and bit-rate details of a photo, video or file. |
| Keep uploading in the background | Settings > Upload settings (jailed) | Off by default. Keeps uploading for as long as iOS or LiveContainer's multitasking window keeps the app running. |
| Hide storage offers | Settings > Appearance | Off by default. Hides the Google One low-storage and upgrade banners of Photos 8.3.0; quota itself is unchanged. Applies at the next launch. |
| Pixel settings | Profile menu | The app's own text says "Pixel" (for example "Upload with Pixel"); the settings entry is named "Pixel settings". Sections: Connection status, Account, Appearance, Google Photos integration, Library, Upload settings, Queue management, Upload history, Updates, Diagnostics, Developer. |
| Google Photos album destination | Uploads > Album | New uploads can be added to an existing Google Photos album or to a new one (created once, after the uploads finish). Album work runs after uploads and never changes upload results; Album status retries failed or uncertain album work. Ported from [nttzb0930/gunshot_for_ntt](https://github.com/nttzb0930/gunshot_for_ntt); see [docs/album-management.md](docs/album-management.md). |
| Integrity report | Settings > Library > Integrity report | Finds uploads Google Photos no longer has (Pixel uploaded them, but a later Check with Google did not find them, for example because they were deleted on photos.google.com) and offers to check again or upload them again. Also lists uploads whose queue copy is missing or damaged (they can never finish) and leftover queue files taking space, with buttons to remove them. Whether an item uses storage is not shown: Google does not report it. |
| Live Photos and capture dates from Files | Uploads > Choose from Files | A still and its video with the same name in one folder (`IMG_1.HEIC` + `IMG_1.MOV`) upload as one Live Photo when their Apple Live Photo identifiers match (the same check the upload uses); other files still upload separately. An XMP sidecar (`IMG_1.HEIC.xmp` or `IMG_1.xmp`, in a chosen folder) gives a file its capture date. Google Photos still prefers a date stored inside the file itself. |
| Upload from links | Uploads > Upload from links | Paste links to photos or videos, one per line (up to 10,000 links). Pixel downloads each one and uploads it. One link to a shared album uploads everything in it, however large (the services' own limits apply: a Google Photos album holds up to 20,000 items; Pixel's guard is 100,000 per paste), with a live count while a large album is read: Google Photos shared albums and links, iCloud Shared Albums (`icloud.com/sharedalbum/…` and the newer `photos.icloud.com/shared/album/…`, which keeps the originals), and iCloud Links ("Copy iCloud Link", which keep the originals and Live Photos). The older iCloud Shared Albums only keep smaller copies (photos up to about 2048 pixels, videos at 720p), and Pixel says so before it starts. Dropbox and Google Drive file links are turned into direct downloads; web pages and folder links are refused with a clear reason, and one bad link does not stop the rest. |
| Network servers (NAS) | Uploads > Network servers | Save SMB servers (Windows and Mac file sharing, Synology, QNAP, TrueNAS and most NAS, and servers that speak only SMB1 such as an AirPort Time Capsule, which has no WebDAV) and WebDAV servers (Nextcloud, NAS WebDAV), browse their folders with photo and video thumbnails (read from the few parts of each file they need, not the whole file), and upload selected files (Select all / Deselect all), a folder, or a folder with all its subfolders. Passwords are kept in the iPhone's keychain. A self-signed HTTPS certificate can be trusted once by its fingerprint. Each file is downloaded, then queued like a file from Files; Pixel checks there is room for both copies first. For a server at home, allow Local Network for LiveContainer in iOS Settings > Privacy & Security > Local Network. SMB2 and SMB3 use [go-smb2](https://github.com/hirochachacha/go-smb2) (BSD-2-Clause); SMB1 servers get a small built-in client that signs in with NTLMv2 or NTLMv1 and never sends a plain-text password. |
| Resume a stopped upload | Uploads > Resume upload | An upload from a network server, links or Files is saved when it starts. If the app closes, iOS stops it in the background, the connection drops or you tap Stop preparing, **Resume upload** shows what is left (for example "NAS · /DCIM · 780 of 1600 left") and continues from there; an upload iOS stopped in the background continues by itself when the app is back. Files from an external drive are reopened from Files' saved access; if Files can no longer open them, choose the same folder again (uploaded files are skipped). **Discard** forgets the stopped upload, and so does Clear all tasks. |
| Already uploaded files are skipped | Uploads > Network servers, Choose from Files | Pixel remembers each uploaded file by name, size and date, also after Clear completed history. A server folder shows "1600 photos and videos · 821 uploaded · 3 in the queue" and marks each file Uploaded, In the queue or Failed; **Upload the N not yet uploaded** and "Upload this folder and its subfolders…" leave out what Pixel already has, and every server or Files upload skips files already uploaded or queued before downloading them ("Already uploaded or in the queue: 821"). Failed files are uploaded again. The queue's content check still catches the same file under another name. Files Pixel has no record of, for example ones uploaded before this version or before clearing the history, can be checked with **Check with Google…** (folder Upload menu, or before uploading a folder with its subfolders): each file is read from the server, three at a time, and looked up in Google Photos by its exact contents; nothing is uploaded, and files found count as uploaded from then on. |
| Faster uploads from servers | Uploads > Network servers | Server files download three at a time, each over its own connection, while the one before is being queued (within 1 GB and the free space for downloads). Each file is still downloaded whole and checked against its size; nothing is recompressed. A dropped connection is tried again after 5 and 10 seconds before the upload stops. |
| Choose photos and videos without a limit | Uploads > Choose photos and videos | Pixel's own library grid replaces the iOS picker (100 items per selection): newest first, tap to select, touch and hold to select everything between that item and the last one tapped, **Select all**, **Select not backed up** and **Deselect all**. Each item shows whether Pixel uploaded it, Check with Google found it, it is waiting in the queue or its upload failed. **Check with Google…** looks up the selected items that have no proven copy; **Upload N selected** queues them through the same batch import as an album, and offers to leave out the ones already uploaded, in Google Photos or in the queue. |
| Copy to other accounts | Settings > Library > Copy to other accounts (jailed) | Copies the photos and videos in this iPhone's library (including iCloud Photos) to up to 10 other Google accounts. Each file is uploaded again from this iPhone through the Pixel profile, so it keeps its original bytes, date and location and does not use the account's storage. **Copy all photos and videos** skips what an account already has; **Copy new photos automatically** copies items taken after you turn it on, while Google Photos is open. The main account's uploads go first, copies never count as the main account's backup, and copies you remove from the queue are not queued again until you use Copy all. Each account is signed in once on Google's page in a private web view; that sign-in is stored in the app and gives it full access to the account (remove the account to delete it). Not copied: items that exist only in Google Photos, albums, favourites and edits made in Google Photos; deleting a photo does not delete its copies. The sign-in flow is adapted from [g8row/PhotosBackup](https://github.com/g8row/PhotosBackup) (MIT). **Copy a Google Photos library** (same screen) is for photos that are not on this iPhone: sign in to the account that has them (only read), read its photo list, check the accounts to receive them and choose how many to copy, oldest or newest first. Each file is downloaded once, checked against Google's fingerprint of the original, uploaded to the accounts that lack it and deleted from the iPhone; Live Photos go as a pair, and a video without a location gets the one Google Photos lists. It follows the upload settings, keeps the screen on and runs while Google Photos is open; finished files are not copied again. Not copied: the trash, albums, favourites and descriptions. Library reading follows [xob0t/google_photos_mobile_client](https://github.com/xob0t/google_photos_mobile_client) (MIT). |
| Check with Google for Files | Uploads > Choose from Files | After choosing files or folders, Pixel says how many are already uploaded or queued (they are left out) and offers **Check with Google…** for the ones it has no record of: each file is read on the iPhone and looked up in Google Photos by its exact contents, three at a time; nothing is uploaded, and files found count as uploaded from then on. The check can be stopped; the upload question then comes back with what is left. |
| Clear failed uploads / Clear all tasks | Settings > Queue management | **Clear failed uploads** removes failed uploads and their prepared copies. **Clear all tasks** stops running uploads and a running import, then removes every task (queued, failed, completed and imports in progress) with its prepared copies. Both ask first; items already in Google Photos stay there, and the upload history Library tools use is kept. Ported from [tqmane/gunshot#79](https://github.com/tqmane/gunshot/pull/79) by seiry. |
| Keep the screen awake during uploads, Auto-dim screen | Settings > Google Photos integration | While Google Photos is in the foreground and uploads or an import run, the screen does not auto-lock; it is handed back when the work ends, the network drops, the sign-in is lost or the app leaves the foreground (a value Google Photos set itself, for example during video playback, is left alone). **Auto-dim screen** (off by default) lowers the brightness and covers the screen with black after 30 seconds without touches; a tap wakes it to the brightness you had. Library checks share the same keep-awake, so neither turns the screen lock back on under the other. Ported from [tqmane/gunshot#80](https://github.com/tqmane/gunshot/pull/80) by seiry. |
| Developer link | Settings > Developer | GitHub [@caliboycoder](https://github.com/caliboycoder). |
| Unlimited storage card | Settings > Appearance > Show unlimited storage | Photos 8.3.0 hid the profile-menu storage card for accounts without quota data, and OneGoogle's Google One card source dropped Photos' own storage card. With the setting on, the card is shown and labelled "Unlimited storage" (display only; Google One offer cards in the menu are hidden while it is on). |

### Copy a library to other accounts from a Mac

The app can copy a library itself (above). For large libraries a Mac can run unattended: `bash scripts/mac-copy.sh` (needs Go, the Xcode command line tools, Python 3 and `brew install exiftool`) copies one account's library to other accounts through the same Pixel profile:

1. Sign in to the account that has the photos, and to each account that should receive them. Sign-ins are kept in the Mac's keychain.
2. **Copy photos** asks how many to copy this time (any number, or all), oldest or newest first. Run it again to continue; finished files are not copied again, and Ctrl-C is safe. Google limits how fast videos can be downloaded: the videos it refuses are set aside while photos go on, tried again after a wait (5 minutes, doubling to an hour), and left for a later run if the limit stays. Files that keep failing are tried last and do not stop a run; menu option 7 writes a report on them. For a few items Google lists a fingerprint that matches nothing it serves: such a file is copied only when the original\'s address gives exactly the listed size, and is listed in `unconfirmed.txt`.

Each file is downloaded once, checked against Google's fingerprint of the original, uploaded to the accounts that lack it and deleted from the Mac. The Mac and the app keep separate records: photos the account already has are recognised either way, but do not copy the same videos from both. Photos are copied byte for byte, and Live Photos as a pair. A video that has no location inside, while Google Photos lists one, gets it written into the file (nothing is re-encoded). The source account is only read. Not copied: the trash, albums, favourites and descriptions added in Google Photos. Library reading follows [xob0t/google_photos_mobile_client](https://github.com/xob0t/google_photos_mobile_client) (MIT); the sign-in flow is adapted from [g8row/PhotosBackup](https://github.com/g8row/PhotosBackup) (MIT).

## 📱 Screenshots

<p>
  <img src="docs/images/unlimited-storage.png" width="240" alt="Unlimited storage card in Google Photos profile menu">
  <img src="docs/images/profile-menu.png" width="240" alt="Pixel settings entry in profile menu">
</p>
<p>
  <img src="docs/images/upload-settings.png" width="240" alt="Upload settings showing signed-in account and quality profiles">
  <img src="docs/images/backup-routing.png" width="240" alt="Native backup routing settings">
  <img src="docs/images/appearance-settings.png" width="240" alt="Appearance settings for language and unlimited badge">
</p>

---

## 📦 Package

| File | Where to get it | Use |
| :--- | :--- | :--- |
| `GooglePhotosBackup.dylib` | [Latest release](https://github.com/caliboycoder/Google-photos-ios/releases/latest) | A standalone library that runs inside the Google Photos app (no Cydia Substrate needed). Uploads run while the app is open. |

---

## 🚀 Installation

### Sideloading / TrollStore / LiveContainer (Non-Jailbroken)

- **Using LiveContainer** (what this project is tested with):
  1. Download `GooglePhotosBackup.dylib` from the [latest release](https://github.com/caliboycoder/Google-photos-ios/releases/latest).
  2. Put it in the LiveContainer Tweaks folder used by Google Photos, with no other copy of this tweak enabled there (including an older `GunshotJailed.dylib`).
  3. Open Google Photos from LiveContainer. Later versions install from **Pixel settings > Updates > Check for updates**; close and reopen the app to apply.
  - Photo access is granted to LiveContainer itself (iOS Settings > LiveContainer > Photos).
- **Using Sideloadly or TrollStore** (not tested here):
  - Inject `GooglePhotosBackup.dylib` into your decrypted Google Photos IPA (in Sideloadly, **Advanced Options → Inject dylibs/frameworks**), then install. Check for updates cannot replace a copy injected into an IPA; it opens the release page instead.

If you installed an earlier release as `GunshotJailed.dylib`, Check for updates keeps working and keeps that file name. To use the new name, delete the old file and import `GooglePhotosBackup.dylib`; your accounts, settings and queue stay.

See the [Jailed Installation Guide](docs/jailed.md) for details.

> [!IMPORTANT]
> **Inject and enable the tweak BEFORE signing into your Google account.**
> It includes automatic SSO identifier and Keychain corrections to prevent sideload sign-in issues.
> If you encounter sign-in issues on specific older configurations, see the [legacy login workaround in the Jailed guide](docs/jailed.md#issue-68-legacy-login-workaround).

---

## 📖 How to Use

1. **Launch Google Photos and Sign In**
   - Pixel automatically connects to your active Google account in the background. No manual token setup needed.
2. **Review Upload Settings**
   - Tap your **Profile icon → Pixel settings**.
   - Choose your desired upload quality (Original / Storage Saver / Account Storage).
3. **Upload Photos & Videos**
   - **Automatic Native Backup**:
     - Turn on **Route manual and automatic backups through Pixel** in settings (ensure Google Photos' built-in backup is also enabled).
     - Photos will automatically route through Pixel's Pixel-spoofed queue. See [Native Backup Routing](docs/native-routing.md).
   - **Manual Upload**:
     - Tap **Uploads → Choose photos and videos** and select any number of items (Select all, Select not backed up, or touch and hold for a range).
     - Or choose **Choose album** to queue entire albums at once (see [Bulk Import Guide](docs/bulk-import.md)).

> [!NOTE]
> Uploading occurs while Google Photos is active in the foreground. Keep the app open while uploading. While uploads or an import run in the foreground, the screen does not auto-lock; turn on **Auto-dim screen** under **Google Photos integration** to darken it after 30 seconds without touches (tap anywhere to wake).

---

## ⚙️ Quality Profiles

| Setting | Spoofed Device | Upload Policy |
| :--- | :--- | :--- |
| **Original** | Pixel XL (Pixel 1) | Original quality with zero Google account quota usage. |
| **Storage Saver** | Pixel 2 | High quality compressed by Google with zero quota usage. |
| **Account Storage** | Pixel 8 | Original quality consuming standard Google account quota. |

---

## 📚 Documentation

- [Documentation Portal](docs/README.md)
- [Jailed / Sideloading Guide](docs/jailed.md)
- [Native Backup Routing Guide](docs/native-routing.md)
- [Bulk Import & Troubleshooting](docs/bulk-import.md)
- [Development, Building & Testing](docs/development.md)
- [Architecture & Design Details](docs/architecture.md)
- [Device Validation Checklist](docs/device-validation.md)
- [Localization Guide](docs/localization.md)
- [Google Photos Analysis Index](docs/analysis/index.md)

---

## 💬 Community

Report problems with this fork on [GitHub Issues](https://github.com/caliboycoder/Google-photos-ios/issues).

---

## ⚠️ Disclaimer

This is an unofficial open-source project and is not affiliated with, authorized, or endorsed by Google LLC or Apple Inc. Provided **"as is", without warranty of any kind**. Google may change policies or backend APIs at any time, which could impact quota calculation or account standing. Always keep an independent backup of your original media. Google Photos binaries, signing certificates, and proprietary credentials are not distributed in this repository.

---

## 📄 License

- **This project** (based on [tqmane/gunshot](https://github.com/tqmane/gunshot)): [GNU General Public License v3.0 or later](LICENSE) (C) 2026 tqmane; changes in this fork (C) 2026 caliboycoder, under the same license
- **Bundled gotohp Core**: [MIT License](GotohpCore/upstream/LICENSE) (C) 2024 xob0t
- Other third-party dependencies retain their respective licenses (see `ThirdPartyNotices.txt` in release archives).
