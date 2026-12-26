# sbx-projects for iPhone and Apple Watch

A SwiftUI app for checking on and messaging the agents that `sbx-projects api` serves from your Mac. It needs iOS 17, and its Apple Watch app watchOS 10. Its one package dependency is [SwiftTerm](https://github.com/migueldeicaza/SwiftTerm), pinned to 1.18.0, the last release without a build plugin Xcode asks you to trust.

## Building

Open `SbxProjects/SbxProjects.xcodeproj` in Xcode 26 or later. SwiftTerm has Metal shaders, so Xcode needs its Metal Toolchain; install it from Xcode > Settings > Components, or with `xcodebuild -downloadComponent MetalToolchain`. The app folder is synchronized with the project, so new files in `SbxProjects/SbxProjects/` are built without adding them by hand. `SbxProjects/Info.plist` is merged with the keys Xcode generates; it adds Local Network and camera access, Bonjour browsing for `_sbxp._tcp`, the `sbxp://` URL scheme, and turns App Transport Security off so the app can reach the Mac's self-signed certificate at a Tailscale address (every connection is pinned to the paired Mac's certificate instead).

The iPhone app embeds the watch app, so building it needs Xcode's watchOS platform as well (Xcode > Settings > Components). To run on your own devices, choose your team for both targets under Signing & Capabilities. The watch app's bundle ID has to be the iPhone app's followed by `.watchkitapp`, and `WKCompanionAppBundleIdentifier` in its build settings has to be the iPhone app's; change all three together.

## Trying it

```sh
./sbx-projects api --demo --pair
```

Run the app on a phone on the same Wi-Fi network as the Mac (the simulator can't scan QR codes, but it can pair by picking the Mac under On this network and typing the code). Scanning the QR code with the Camera app works too; it opens the app.

## How it fits together

Paths are under `SbxProjects/SbxProjects/`.

| File | What it holds |
|---|---|
| `Model/Models.swift` | The JSON types from `internal/api/views.go` |
| `API/APIClient.swift` | Requests, the event stream, the terminal's WebSocket, and certificate pinning |
| `API/Pairing.swift` | The paired Macs, each with every address it can be reached at, and which one is shown; their Keychain tokens, the pairing link, Bonjour browsing, and asking all of a Mac's addresses at once |
| `App/AppModel.swift` | The state the views show, kept live from the event stream |
| `Views/` | One file per screen, plus shared components and the markdown renderer |
| `Views/TerminalScreen.swift` | The attached terminal: SwiftTerm fed from the WebSocket, detaching in the background and attaching again on return |
| `API/WatchLink.swift` | What the iPhone and watch say to each other, built into both |
| `API/WatchRelay.swift` | The iPhone's side of it: tells the watch which Mac to show, and carries its requests there |

The app keeps the event stream open while it is in the foreground and reconnects when it comes back. When the Mac stops answering, it looks for it again over Bonjour by the ID in its TXT record, in case its address changed.

## The watch app

Its own files are under `SbxProjects/SbxProjectsWatch/`. It also builds the iPhone's `Models.swift`, `Chat.swift`, `APIClient.swift`, `Pairing.swift` and `WatchLink.swift`; code there that the watch can't use is inside `#if !os(watchOS)`.

| File | What it holds |
|---|---|
| `App/WatchModel.swift` | The chat, the sandboxes, and the way to the Mac |
| `App/TerminalModel.swift` | An attached terminal: the screen the server draws, and input to it |
| `App/PhoneLink.swift` | The watch's side of WatchConnectivity |
| `Views/` | One file per screen, with sample data for the previews |

watchOS doesn't let an app like this one use WebSockets or Bonjour ([TN3135](https://developer.apple.com/documentation/technotes/tn3135-low-level-networking-on-watchos)), though the simulator does. So everything the watch does is a plain HTTPS request, and the server draws the terminal for it.

Each request goes one of two ways: straight to the Mac, pinned to its certificate as on the iPhone, or as a message to the iPhone app, which wakes in the background to pass it on. On connecting the watch tries both, giving the direct way a short head start, and keeps the first that answers. The chat streams when direct and is polled through the iPhone. A request that changes something is sent once: if its answer is lost, the watch says it may have arrived and leaves sending it again to you. Sending a chat message again reuses its ID, which the Mac takes only once.

The watch uses the iPhone's token, which it asks the iPhone app for and keeps in its own Keychain. The iPhone passes on only the requests listed in `WatchLink.swift`, and only to the Mac it's showing, so a new kind of request from the watch has to be added there.

To try it in the simulator, run the `SbxProjects` scheme on an iPhone that has a watch paired, pair it with a Mac, then run the `SbxProjectsWatch` scheme on that watch. The simulator can't show whether a real watch reaches your Mac.
