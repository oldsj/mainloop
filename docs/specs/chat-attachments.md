# Chat attachments

Status: **accepted, not implemented**. James accepted this contract on 2026-12-04 (see
[Decisions](#decisions)). Nothing on this page is built yet. It extends two features that are
already implemented and described in [chat](chat.md): [Pasted images](chat.md#pasted-images) and
[Files](chat.md#files). Where this page and those sections differ, those sections describe what
runs today, and this page describes the intended change.

The owner asked for two things in the chat (web, and the iOS app):

1. A plus (`+`) button on the left of the chat input that opens a file picker.
2. Pasting an image straight into the input, attached the same way.

Attachments show in the composer before sending and can be removed. They reach the agent with the
message: images as image content, other files as files the agent can read.

## What exists today

Most of the path is already built (see [chat](chat.md)):

- **Paste and drop of images.** Both work in the main thread's chat view, a worker session's chat
  and the live view. A thumbnail strip with remove controls is shown above the input.
- **A paperclip button** for documents. It is in the chat view only, not in the live view. Its
  picker offers PDF, plain text, CSV, Markdown and JSON, and no images.
- **Upload, then reference.** Uploads go to `POST /sessions/{id}/images` (or `POST /chat/images`)
  and `POST /sessions/{id}/files`. The send then names them in `image_ids` / `file_ids`, and they
  are claimed in the message's own transaction.
- **Storage.** Uploads are stored as Postgres `bytea` in `message_images` and `message_files`.
- **Delivery.** The agent gets each image as an A2A image part. A text file of 64 KiB or less is put
  into the turn's text. Anything else goes as an A2A file part that only the harness sees, so the
  agent has no path to open.

The gaps this page closes:

| Gap                                                                                   | Change                                                                                              |
| ------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------- |
| The paperclip button is not a `+`, and the live view has no attach button at all      | One `+` button on every composer that takes attachments                                             |
| The picker cannot pick images, so a phone has no way to attach a photo                | The picker takes images and documents; each goes to its own strip                                   |
| Only five document types are allowed; a `.go`, `.yaml` or `.log` file is refused      | Any UTF-8 text file is accepted, plus PDF                                                           |
| A PDF or large file is not a file the agent can open                                  | The workspace runtime saves every attachment under `/data/attachments/` and the turn names the path |
| The server trusts the declared type                                                   | The server checks the leading bytes against the declared type                                       |
| A message can carry 20 × 5 MiB images plus 5 × 10 MiB files in one A2A turn           | A 20 MiB total per message                                                                          |
| The remove control is 20 px on a phone                                                | It gets a full touch target                                                                         |
| A slash command sent with only images is run as a command, and the images are dropped | A message with any attachment is always sent as a message                                           |

## Decisions

James decided these on 2026-12-04:

- **Files reach the agent in its workspace.** The kagent fork writes each attachment to
  `/data/attachments/<message-id>/<name>`. There is no MCP `read_attachment` tool: a tool cannot put
  a file on disk, and a large PDF would overflow its output.
- **Retention.** An attachment is kept as long as its message.
- **File types.** Any UTF-8 text file with no NUL byte, plus PDF.
- **The `+` button** replaces the paperclip and the `❯` mark in every composer that takes
  attachments.
- **Archives and office documents** are refused.

## Upload flow

Unchanged: **upload, then reference.** Each attachment is uploaded on its own, as a JSON body with
base64 data, when the owner presses send. The send then carries the returned ids. This is kept
because:

- each request stays under its route's body cap, with no multipart parser;
- a retried send reuses the same ids and does not upload the bytes again;
- the claim is idempotent per message id, like the send itself.

Uploading at pick time, rather than at send, is not proposed. It would leave more unclaimed uploads
behind for every attachment the owner removes.

## Limits

| What                           | Limit                                                                                                                               | Why                                                                                                                                                                                                                              |
| ------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Image types                    | PNG, JPEG, WebP, GIF                                                                                                                | The raster formats Claude accepts as image content. Not SVG, which can carry script. Not HEIC: iOS converts a picked photo to JPEG.                                                                                              |
| File types                     | PDF, and any file whose bytes are valid UTF-8 text with no NUL byte (source code, logs, YAML, diffs, CSV, Markdown, JSON and so on) | An agent reads text and PDF directly. Archives, office documents, audio, video and binaries are refused: the agent cannot read them without tools the workspace may lack, and they are the usual carriers of executable content. |
| One image                      | 5 MiB decoded                                                                                                                       | Anthropic's per-image limit. The browser shrinks a larger photo before upload (below) instead of refusing it.                                                                                                                    |
| One file                       | 10 MiB decoded                                                                                                                      | Unchanged. It fits the upload route's body cap (about 14 MiB of base64).                                                                                                                                                         |
| Images per message             | 20                                                                                                                                  | Unchanged. It matches Claude's per-turn image count in its own apps.                                                                                                                                                             |
| Files per message              | 5                                                                                                                                   | Unchanged.                                                                                                                                                                                                                       |
| All attachments on one message | **20 MiB decoded** (new)                                                                                                            | The A2A turn carries every byte inline as base64 (×4/3, about 27 MB). Anthropic refuses a request over 32 MB, and images and PDFs reach the model as content blocks, so a larger turn would fail after it is recorded.           |
| Unclaimed uploads per session  | 40 images; 10 files or 50 MiB                                                                                                       | Unchanged. An upload unclaimed for a day is deleted on the session's next upload.                                                                                                                                                |

A refusal is `422` with a reason that names the limit. The web checks the same limits before
uploading, so a refusal normally never needs a round trip.

**Large photos.** The browser downscales a picked or pasted image over 5 MiB before upload. It
scales the long edge to 2048 px and re-encodes as JPEG at quality 0.85. If the result is still over
5 MiB, the image is refused. Claude resizes images beyond about 1568 px on the long edge anyway, so
the model sees no difference. The workspace copy is the downscaled one.

## Type checking and security

- **The server sniffs every upload.** It reads the leading bytes and the declared type must match:
  the PNG, JPEG, GIF or WebP signature for images, `%PDF-` for a PDF, and valid UTF-8 with no NUL
  byte for text. A mismatch is `422`. A renamed executable or archive (ELF, PE/`MZ`, Mach-O, zip,
  gzip) fails this check whatever its name or declared type.
- **Text is stored as text.** A text file the owner picks is uploaded with its own name and media
  type `text/plain`, unless it is one of the named text types (`text/csv`, `text/markdown`,
  `application/json`). The name only chooses the file name in the workspace; nothing is interpreted
  by extension.
- **Nothing is executed or rendered by Mainloop.**
  - The web renders only the four raster image types, from a `data:` URL.
  - Files are offered only as downloads (as today), never shown inline.
  - The workspace copy is written with mode `0644`, never executable.
- **Names.** File names stay plain names (at most 200 characters, with no path separator or control
  character). The workspace path is built from the cleaned name, never from a client path.
- **Owner only.** Uploading and reading go through the owner's authenticated API. The session must
  be the owner's, or the answer is `404`. An agent sees only the attachments of messages delivered
  to its own session, through its own workspace copy. There is no agent-facing route that reads
  another session's files.

## Delivery to the agent

- **Images** go as an A2A image part, as today. The claude harness turns each one into an Anthropic
  image content block. Each image is also saved in the workspace (below), so the agent can copy it
  or reference it by path.
- **A small text file** (64 KiB or less) is also put into the turn's text between marker lines, as
  today. That way the agent reads it even if the harness ignores file parts.
- **Every file and image becomes a file in the workspace.** Each A2A part carries the metadata
  `mainloop.dev/attachment-path` set to `<message-id>/<name>`. Before the turn reaches the model,
  the workspace runtime (the kagent harness in the `oldsj/kagent` fork) writes the part's bytes to
  `/data/attachments/<message-id>/<name>`.
  - That directory is outside the repository checkout, so an attachment is never committed by
    accident.
  - It persists with the workspace's `/data`, like other workspace state.
  - Two attachments with the same name on one message get `-2`, `-3` and so on before the
    extension. Mainloop picks the names, so the path in the text and on disk agree.
- **The turn's text names each attachment** with its name, type and size. Once the runtime writes
  files, the text also gives the path:

  ```text
  [The owner attached a file: report.pdf (application/pdf, 1.2 MiB), saved at /data/attachments/<message-id>/report.pdf]
  ```

  Mainloop cannot see whether a harness wrote the file. So the path is added to the text only when
  the server setting `ATTACHMENTS_IN_WORKSPACE` is on. It is off by default, and is switched on
  through GitOps once the harness change is deployed and the live proof below passes. Until then,
  the text says "sent as a file part of this message", as today.

- **PDFs.** The claude harness may also pass a PDF to the model as a document block. This is not
  measured, and the contract does not depend on it.
- **Codex.** Writing the files is the harness's job for both providers. How the codex harness
  presents an image to its model is unverified and stays a follow-up.

## Storage, retention and deletion

- **Storage.** Bytes stay in Postgres (`message_images`, `message_files`). There is still no object
  store. With one owner and a 20 MiB cap per message, bytea is enough. Revisit if attachment bytes
  reach the gigabytes.
- **Retention.** A claimed attachment lives as long as its message, as today. A message lives until
  its session is deleted, which cascades to its images and files. The bytes do not expire after
  90 days as transcripts do (decided, see [Decisions](#decisions)).
- **Workspace copies** are deleted with the workspace.
- **Removing a chip before sending** deletes nothing on the server, because nothing was uploaded
  yet. An upload left behind by a failed send is unclaimed, and is deleted after a day as today.

## Composer

- **The `+` button.** It is the first control in the input box, on the left, in every composer that
  takes attachments: the main thread's chat view, a worker session's chat and the live view.
  - It takes the place of both the paperclip and the `❯` mark in that box, so the main thread looks
    the same in either view and a phone keeps the width for text.
  - It is named "Attach files or images" (`data-testid="composer-attach"`). It is a full control
    size: 44 px on touch.
  - It is off until the thread's session is known, as the paperclip is today, and while the input
    is locked.
- **The picker.** The `+` opens the platform's file picker, with multiple selection allowed. Its
  `accept` list names the four image types, PDF, `text/*` and the common text extensions
  (`.md`, `.csv`, `.json`, `.yaml`, `.yml`, `.toml`, `.log`, `.diff`, `.patch` and common source
  extensions). A desktop browser's "All files" still lets any file through to the checks below.
  - A picked image goes to the thumbnail strip.
  - Any other picked file goes to the file chips, after the client checks that its first 8 KiB are
    text (or that it is a PDF).
- **Paste.** Pasting an image into the input attaches it, as today. Pasting a non-image file copied
  in the OS file manager attaches it as a file chip. Pasted text stays text.
- **Drop.** Dropping on the input bar works as today: images go to the strip and other files go to
  the chips.
- **Previews.**
  - An image shows as a 56 px thumbnail.
  - A file shows as a chip with its name and size.
  - Each one has a remove control with a full touch target.
  - On a phone, thumbnails and chips sit in one row that scrolls sideways, so the text box and send
    button stay in view with the keyboard open.
- **Errors.** Errors show inline above the box, one line for each refused item, with its name and
  the reason:
  - "photo.heic: not a supported type"
  - "scan.pdf: over 10 MiB"
  - "Only 5 files per message"
  - "Over 20 MiB attached in total"

  If an upload or the send fails, the text and every attachment go back into the composer.

- **Sending.** An attachment alone is enough to send. A message with any attachment is always sent
  as a message, never run as a slash command.
- **In the transcript.**
  - The chat view shows images as a gallery and files as download chips, as today.
  - The live view's line under a sent message counts both, for example `⎿ 2 images, 1 file
attached`.

## iOS app

The iOS app has no native composer. The chat is the web app inside a `WKWebView` (see
[iOS app](ios-app.md)), so everything above applies on the phone with no Swift chat code.

- **The `+` button** opens WebKit's own sheet: Photo Library, Take Photo and Choose File.
  - Photo Library needs no permission.
  - Take Photo needs `NSCameraUsageDescription` in the app's Info, or the app stops when it is
    chosen. The app gets this string: "Mainloop uses the camera only when you take a photo to attach
    to a message."
- **HEIC.** WebKit converts a picked HEIC photo to JPEG when the `accept` list does not name HEIC.
  This is not measured; the browser downscale above covers the size either way.
- **Paste.** Pasting an image from the edit menu works where WebKit hands the page the image as a
  clipboard file. This is not measured on a device.
- **The Swift client is unchanged.** Its generated client covers only device, approval and
  attention operations.

## Not in scope

- Multipart or streaming upload.
- An object store.
- Attachments on a task's follow-up box.
- Archives, office documents, audio and video.
- Rendering a PDF inline.
- Changes to `share_file` (agent to owner).

## Proof

- **Default tests use fakes and fixtures:**
  - the server's sniffing and per-message total, against a scratch PostgreSQL;
  - the A2A part metadata and turn text, against the fake kagent;
  - the composer with MSW;
  - a browser test of `+`, pick, remove and send at desktop and phone widths, against the fake
    runner.
- **The live proof is opt-in and bounded.** On mainloop-dev, the owner or a task attaches a small
  PNG, a small PDF and a `.go` file to one message. The agent describes the image and reads both
  files from their `/data/attachments/` paths. Only then is `ATTACHMENTS_IN_WORKSPACE` switched on
  in production, and the [chat](chat.md) sections are updated to say what is measured.
