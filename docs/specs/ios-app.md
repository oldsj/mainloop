# iOS app

An iPhone app for the owner: the web app in a native shell that holds the device's key. The source is in `ios/`; see [ios/README.md](../../ios/README.md)
to build it.

## Implemented

Built and tested as far as CI reaches (see [Not proven](#not-proven)). A TestFlight build has been
installed on a phone and reached pairing, which failed on fractional-second timestamps (fixed in
#589); a completed pairing and a delivered notification are not yet confirmed.

The app is a shell around the web app: Mainloop's own web UI in a web view, with native only for
what must stay on the phone: sign-in and pairing, the device key, and notifications. The native
screens use the web app's default theme (`eighties` in
`web/design/tokens.json`; a test checks every colour against it), square corners and the system
monospaced font, which is the font the web's stack (`ui-monospace`) resolves to. The app icon is
the web's mark, `>_` (`web/public/favicon.svg`), drawn by `ios/Design/make-app-icon.py`.

### First run

1. **A build that names no server** (an empty, invalid or placeholder `MAINLOOP_ORIGIN`:
   `*.example.test`, `*.example`) shows "No server in this build" and which settings to set. It
   never shows a raw error.
2. **Welcome.** **Sign in with Pocket ID** pairs this iPhone (below). A build without a Pocket ID
   issuer and client says sign-in isn't set up and which settings it needs. A failed sign-in says
   what to do in a sentence (Mainloop refused this account or client; Pocket ID or the server
   can't be reached, so connect to the home network or its VPN); a cancelled one says nothing.
   Debug builds also offer **Open without pairing**, which opens the web app as a browser would,
   for a server whose authentication only observes; This iPhone then offers **Pair this iPhone**.
3. **Paired:** where the request key lives, and the server.
4. **Notifications:** **Turn on notifications** asks iOS's permission; **Not now** skips it.
5. **Quickstart:** two cards (the inbox, This iPhone), then **Open Mainloop**.

Steps 3 to 5 show once per pairing; after that the app opens straight into the web app. If the
server stops knowing the device (revoked elsewhere, or its key reset), the app deletes its key
and the web view's data and returns to Welcome, saying why.

### Pairing

**Sign in with Pocket ID** makes a new request key in the Secure Enclave, opens Pocket ID in a
private browser session (no shared cookies; it always asks) for that key, and registers the phone
([devices](devices.md)). From then on every request the app makes itself is signed with that key.
The simulator, which has no Secure Enclave, uses a software key; a phone never does.
Signing out deletes the key.

### The web app in the app

- **The session.** A paired phone starts a device web session with a signed
  `POST /devices/current/web-session` ([devices](devices.md#the-apps-web-view)) and sets its token
  as the cookie `__Host-mainloop-device` (host-only, `Secure`, `HttpOnly`, `SameSite=Strict`, no
  expiry) before the page loads. The session lasts an hour; the app starts a new one ten minutes
  before it ends while open, on returning to the foreground with ten minutes or less left, and when
  the page reports a `401` (at most once every 30 seconds), then reloads. Each new session ends the device's earlier ones.
- **The website data store** is the default, persistent one, so the page's own settings (its
  theme, for one) survive a relaunch. The session cookie has no expiry, so it doesn't outlive the
  app, and is set again at each launch.
- **Navigation.** The main frame stays on Mainloop's origin (same scheme, host and port). A link to
  another web page opens in a Safari sheet with Safari's own cookies. Any other scheme, including
  `javascript:` and `data:`, is refused. Frames inside a page (a workspace preview) may load web
  pages, but the message handler never answers them.
- **The message handler,** `mainloop`, answers only the main frame, and only while that frame's
  security origin and URL are Mainloop's. The page never holds a key, the session's token or a
  signature:
  - **`sessionExpired`** starts a new session and reloads the page.
  - **`openDeviceSettings`** opens **This iPhone**.
- **Unreachable.** If the session can't start or the first page doesn't load, the app shows the
  mark, a sentence and **Try again**. The sentence says why: connect to the home network or its
  VPN; the server is too old for device web sessions; the first page was sent to another site (a
  gateway sign-in this app can't complete, which the server's gateway must let a device's web
  session past, see [devices](devices.md#through-the-gateway)); or the first page didn't finish
  loading in 25 seconds. The mark and spinner never wait longer than that. Proposed, with the
  gateway's check ([devices](devices.md#through-the-gateway)): when the first page is sent to
  another site, the app first starts a new web session and reloads once, so a session that lapsed
  in the background recovers; only a second such page shows Unreachable.
- **This iPhone** (from the web app's Settings): the device, where its key lives, notifications
  (with **Turn on notifications** or **Open iOS Settings**, and a token Apple stopped accepting),
  and **Sign out**, after a confirmation. Sign out ends the device's web sessions
  (`DELETE /devices/current/web-session`), revokes the device, deletes its key, clears the web
  view's data, unregisters from APNs and clears the badge and delivered notifications. Offline,
  the key and data are still deleted.

### iPhone Duo

The app fills both displays in every pose. Native screens stay in the safe area and size by the
space they have (no idiom, orientation or screen checks). The web view runs edge to edge: the page
pads itself with `env(safe-area-inset-*)`, including the status bar's column on the right edge of
the inner display. The web app shows its desktop layout on the inner display and its phone layout
on the outer one ([layout](layout.md#desktop)). See [ios/README.md](../../ios/README.md#iphone-duo)
for the App Store's iPhone Duo screenshots.

### Notifications

Through APNs (the server side is in [push notifications](push-notifications.md)):

- **When it asks.** At the first-run step, or from This iPhone. Never while signed out.
- **The token.** While paired with notifications allowed, the app sends this phone's APNs token to
  `PUT /devices/current/push`, signed with the request key (the web session can't call it), with
  the APNs environment the build's entitlement names: on every launch, on each return to the
  foreground, and whenever iOS hands it a new token.
- **A tap** opens its page in the web app: an attention item `queue:<id>` opens `/inbox?item=<id>`,
  a task its page, anything else `/inbox`. Before the web app is ready, the page opens once it is.
- **In the foreground** a notification shows as a banner and the badge refreshes.
- **The lock screen.** iOS's own **Show Previews** setting decides whether the title and text show
  there. With previews hidden it shows "Mainloop needs you" or "A task changed".
- **No actions** on a notification: a tap opens the card in the app.
- **The badge** is the inbox's count (`GET /attention`), refreshed on returning to the foreground
  and when a notification arrives in the foreground.

## Not built yet

These are planned (see the iOS plan in the pull request that added `ios/`). None is live:

- through the admin gateway once its login lands (see [devices](devices.md), "Through the gateway");
- Approve and Deny as notification actions;
- attaching a photo from the chat's `+` button, including Take Photo, which needs the camera usage string (accepted in [chat attachments](chat-attachments.md#ios-app));
- a build in use from TestFlight: the pipeline (`.github/workflows/ios-release.yml`, [iOS README](../../ios/README.md#release)) has uploaded a build from `main` (the run on 2026-11-29 succeeded); a build has been installed, and its first pairing failed (fixed in #589); a successful
  pairing and everyday use are not yet confirmed.

## Not proven

The app's tests run on the simulator in CI, and its core with `swift test`, with fictional data:
the session's cookie and its renewal, which messages the handler accepts, every navigation
decision, the first-run phases, a notification's page, and the palette against the web's tokens.
The web view itself, the handler's frame and origin check, and the native screens are compiled by
CI but not driven by a test. Request signing is tested with software keys, and a token the app's
code signed is checked by the server's verifier in Go (`server/internal/auth/testdata`). The
only phone run so far is the TestFlight pairing that failed on timestamps (#589). No completed
pairing or notification delivered through APNs is confirmed.

On iPhone Duo, the app has been seen only in the simulator and only at 466 × 678 points, the outer
display's size, even where the simulator drew it on the 2007-pixel panel. Opening and closing the
device need Device Hub's window, so the inner display's own size (669 × 951) is unseen. At
466 × 678 the page gets the status bar's inset on the right and the native screens stay clear of
it. The web app's two layouts at the Duo's sizes were checked in a browser, not on the device.
