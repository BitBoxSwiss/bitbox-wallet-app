# BitBox Android

`make build-android` builds `mobileserver.aar`, which can be imported as a module into an Android project
(Android Studio).

## Android document exports (SEC-G932-PBYF)

Balance statement PDFs, transaction CSVs, notes and logs use `backend/export.Save`.
On Android, `GoViewModel` asks `FileSaveHelper` to launch `ACTION_CREATE_DOCUMENT`
with the suggested filename and its MIME type. Only a confirmed result opens a
provider stream. Go writes to that stream and closes it before reporting success.
Each picker has a unique result key so a late reply cannot select the destination
of a later request.

There is no staging file to recover or delete on startup. If the process stops
after confirmation, the provider may retain an empty or partial document. It
belongs to the user. The app never deletes it or retries the write on restart.

### Copies from earlier releases

Older versions wrote plaintext directly under `getExternalFilesDir(null)`
(`Android/data/<applicationId>/files/`) before showing the picker. Saved and
cancelled exports may both remain there. The files used the same timestamped
names as the suggested documents, with no ownership marker or record of the
chosen destination. Even an exact name match could be the user's only saved
copy, particularly on devices with legacy storage access. The app leaves this
directory untouched. Where the device allows access, review the files and
remove only copies you recognize and no longer need.

### Device checks

On a legacy-storage device and a scoped-storage device, inspect the app's
external files and internal cache before, during and after a save. Cancel a PDF,
stop the process with a picker open, then relaunch and save to a new document.
Repeat with the same suggested name. Verify the saved bytes, check that no
staging files appeared, and confirm any pre-existing files are unchanged.
