# Troubleshooting

If an error message ends with a code such as (MD3002), look it up below. The log has the same code, usually with the exact cause.

## Get the log

- **NOMAD:** open **Supply Depot**, then Media Depot's **Manage → Logs**. It shows the last 500 lines. To search the whole log or download it, use **Service Logs & Metrics** in NOMAD's settings.
- **Docker:** `docker logs media-depot`

Updating or removing the app deletes its log, so copy it first. Times in the log are in UTC unless you set a time zone with `TZ`. If the app does not start, the last line says why, without a code.

## Report a problem

1. Copy the log lines from around the time of the problem.
2. Remove what is private. The log never contains passwords, the setup secret or sign-in sessions. It can contain film titles, file names, search words and addresses in your home network.
3. Open an issue on [GitHub](https://github.com/TheDudeCoder/NOMAD.MediaDepot/issues). Everyone can read it. Report security problems [privately](https://github.com/TheDudeCoder/NOMAD.MediaDepot/security/advisories/new) instead.

## Codes

A code keeps its meaning in all versions. Where nothing is listed to do, the line is only information.

### Starting and stopping

| Code | Meaning | What to do |
|---|---|---|
| MD1001 | The app is ready | |
| MD1002 | The app is stopping | |
| MD1003 | The login is off | Remove `MEDIA_DEPOT_AUTH=none` unless you want this |
| MD1004 | The database was updated for a new version | |
| MD1005 | A problem with a browser's connection | Nothing, unless pages do not load |

### Downloads

| Code | Meaning | What to do |
|---|---|---|
| MD2001 | Files were added to the queue | |
| MD2002 | A download started | |
| MD2003 | A download is complete | |
| MD2004 | You paused or canceled a running download | |
| MD2005 | A download was refused or failed its check | The message says why. Retry if the file was damaged on the way |
| MD2006 | A download was interrupted and is tried again | Nothing. If it happens often, check the internet connection |
| MD2007 | A restart interrupted downloads | Choose **Resume all** |
| MD2008 | The download list could not be read or saved | Check the config folder's free space and permissions, then restart |
| MD2009 | An unfinished file could not be deleted | Check the media drive |
| MD2010 | Nothing was queued, because of a limit or the selection | Change the selection or the limits in **Settings** |
| MD2011 | A download took longer than 24 hours | Retry |
| MD2012 | You paused, resumed, retried or canceled a download | |

### Media drive and Library

| Code | Meaning | What to do |
|---|---|---|
| MD3001 | The media folder cannot be opened | Connect the drive, then restart the app |
| MD3002 | The media folder is not writable | See the cause below |
| MD3003 | No media folder is chosen yet | Choose it in **Settings** |
| MD3004 | The marker file is missing or belongs to another folder | Connect the right drive, then restart the app |
| MD3005 | The marker file cannot be used | The message says why |
| MD3006 | Not enough free space | Free some space, or lower the reserve in **Settings** |
| MD3007 | The free space cannot be read | Check the media drive |
| MD3008 | The media drive is ready | |
| MD3009 | The media drive reported an error | See the cause below |
| MD3010 | A link inside the media folder was refused | Replace it with a real folder |
| MD3011 | A title's `source.json` is damaged or cannot be read, so the Library does not show the title | Restore the file named in the log from a backup, or check its permissions |
| MD3012 | A file was deleted in the Library | |
| MD3013 | A media folder was chosen | |
| MD3014 | A ZIP file could not be sent completely | Nothing if you stopped it, otherwise try again |

Common causes after MD3002 and MD3009:

| Cause in the log | Meaning |
|---|---|
| `permission denied` | User 1000 may not write to the folder. See [Install on Project NOMAD](nomad-installation.md) |
| `read-only file system` | The drive is mounted read-only, often after an error. Check the drive |
| `no space left on device` | The drive is full |
| `input/output error` | The drive or its cable may be failing. Copy your files |

### Sources

| Code | Meaning | What to do |
|---|---|---|
| MD4001 | The source took too long to answer | Try again |
| MD4002 | The source could not be reached | Check the internet connection. The cause can also be a problem at the source |
| MD4003 | The source refused, or its answer was not usable | The message says why |
| MD4004 | The source does not have this title | |
| MD4005 | The source has a problem of its own | Try again later |
| MD4006 | The source did not answer and is asked again | |
| MD4007 | LibriVox did not send chapter names, so other names are used | |

### Sign-in and settings

| Code | Meaning | What to do |
|---|---|---|
| MD5001 | Someone signed in | |
| MD5002 | A wrong user name, password or setup secret | If it was not you, check who is at the address in the log |
| MD5003 | Blocked for five minutes after too many failed attempts | Wait, or see [Forgotten password](operations.md#forgotten-password) |
| MD5004 | The account was created | |
| MD5005 | The password was changed | |
| MD5006 | The user name and password were reset while the login was off | |
| MD5007 | Settings were saved | |

### Unexpected errors

| Code | Meaning | What to do |
|---|---|---|
| MD9001 | Something failed that the app did not expect | Report it with the log line |
| MD9002 | A mistake in the program | Report it with the log line, including `stack` |
