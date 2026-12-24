# sbx-projects on a Wio Terminal

Browse projects and sandboxes, create, stop and delete sandboxes, and attach to them in a terminal of up to
45x17, typing on a Bluetooth keyboard. **Delete sandbox** asks for a second press. Moving off it first cancels.

## What you need

- A Wio Terminal with RTL8720 firmware **2.1.3-ftl**. Stock firmware can't store keyboard bonds. See [rtl8720-firmware README.](rtl8720-firmware/README.md)
- A Bluetooth Low Energy keyboard. Classic-only keyboards can't work.
- Optional: the [Wio Terminal Chassis - Battery (650mAh)](https://wiki.seeedstudio.com/Wio-Terminal-Chassis-Battery_650mAh/),
  whose charge is shown in the header.
- `sbx-projects api` running on a Mac on the same network.
- The Seeed SAMD core 1.8.6 and these libraries:

```sh
arduino-cli config add board_manager.additional_urls https://files.seeedstudio.com/arduino/package_seeeduino_boards_index.json
arduino-cli core update-index
arduino-cli core install Seeeduino:samd@1.8.6
arduino-cli lib install "Seeed Arduino rpcWiFi" "Seeed Arduino rpcBLE" "Seeed Arduino rpcUnified" \
  "Seeed Arduino SFUD" "Seeed Arduino FS" ArduinoBearSSL ArduinoJson \
  "SparkFun BQ27441 LiPo Fuel Gauge Arduino Library"
```

## Flash it

```sh
cd wio
arduino-cli board list   # find the port
arduino-cli compile --upload --fqbn Seeeduino:samd:seeed_wio_terminal -p <port> SbxTerminal
```

## First run

1. Put the keyboard in pairing mode and switch the Wio on. Hold the top-left button (C) during the
   keyboard scan to skip it. Holding C while powering on forgets paired keyboards.
2. Choose a Wi-Fi network and type its password.
3. On the Mac, run `sbx-projects api --pair`.
4. Enter the Mac's IP address and the pairing code, then choose Continue.
5. Compare the certificate on the Wio with the `Certificate` line on the Mac. Continue only if
   they match, because this check is what stops another device on the network impersonating the Mac.

## Controls

| Control | Lists and forms | Terminal |
| --- | --- | --- |
| 5-way up / down | Move | Scroll one step |
| 5-way left / right | Back / open, or change a value | Scroll one page |
| 5-way press | Select | Open the actions menu, or return to the live screen after scrolling |
| Button C (left) | Back | Detach; the agent keeps running |
| Button B (middle) | New sandbox | Cancel dictation. Restart, after the keyboard is lost |
| Double-tap B | | Esc, when attached to an agent |
| Hold B | Clear a New sandbox text field | Ctrl+C |
| Button A (right) | Refresh | Start dictating, then press again to finish |
| Double-tap A | Enter, in the New sandbox form | Enter |

The keyboard's arrows, Enter, Esc and Tab work in lists and forms. In the terminal, every key goes
to the session, including Ctrl and Alt combinations.

## Assistant

**Assistant**, first on the home screen, opens a chat that belongs to no project: ask what your agents
are doing, or have it start sandboxes. It's the same conversation the iPhone and web apps show.
Screenshots it shows you are drawn as a coarse preview; open the chat on a phone or computer to see
them in full.

You can use it by voice alone: press **A**, speak, press **A** again, then double-tap **A** to send.
When it asks you something, type or say the answer's name or "yes" or "no", then send that. Double-tap
**B** stops what it's doing. Holding **B** clears what's typed, then stops, then closes the chat. The
5-way scrolls, and **C** goes back to the home screen while the assistant carries on.

## Dictation

Speak a reply instead of typing it. Set it up once on the Mac, then restart the server:

```sh
brew install whisper-cpp
sbx-projects api whisper   # downloads the 142 MB English model
```

In the terminal, press **A**, speak, and press **A** again. The Mac transcribes the recording with
Whisper and the Wio types the text at the prompt without pressing Enter, so you can edit it with
the keyboard before sending it. **B** cancels. Recordings stop by themselves after 45 seconds.

You don't need a keyboard to finish: double-tap **A** to press Enter, double-tap **B** to press Esc in an agent's terminal, or hold **B** to send Ctrl+C,
which clears the prompt. Ctrl+C goes to the session whatever it's doing, so holding B also
interrupts a working agent.

Say "forward slash" to type `/`. "Forward slash compact" becomes `/compact`, and "src forward slash
main" becomes `src/main`.

The New sandbox form works the same way on its text fields. Hold **B** to clear a field and
double-tap **A** to move on. Spoken branch and kit names become `a-slug-like-this`, branches can include `/`, and a pull
request field keeps only the number.

Audio stays on your network and is deleted from the Mac after it's transcribed.

## Actions menu

Press the 5-way switch in a terminal to open the menu. Move with up and down, press to choose, and
press **C** to close it.

- **Review PR in new sandbox** finds the last pull request link in the agent's last reply and opens
  the New sandbox form with it filled in and Create selected. Double-tap **A** to create it. With the
  Task left empty, the agent reviews the PR. The link must be on the same repository as the project.
- **Copy last reply** keeps the agent's last reply on the Wio, up to 1,000 bytes, until it restarts.
- **Paste copied reply** types it at the prompt of any sandbox without pressing Enter. It's flattened
  to one line so that pasting can't submit it.

## Text size

Choose **Settings > Text size** with left and right: Small (45x17), Medium (35x15) or Large
(32x11). It applies at once and is remembered. Reattach to use a new size in a session.

## Battery

With the battery chassis attached, the header shows the charge, such as `87%`, next to the keyboard
status. It turns yellow at 25% and red at 10%, and `↯` marks it charging. The terminal's top row is
the session's, so the level isn't shown while attached. The level updates every 5 seconds. Without a
battery the gauge can't be read and nothing is shown.

## Limits

- Scrolling uses tmux's history, so it works when attached to an agent but not in a shell.
- If the keyboard disconnects, reconnecting needs a restart, as rpcBLE allows one client per boot.
- The keyboard layout is US.
- Characters outside the built-in font, such as CJK and emoji, show as `?` at the correct width.
- The Wi-Fi password and device token are stored unencrypted in the last sector of the QSPI flash.
  If the Wio is lost, run `sbx-projects api devices rm "Wio Terminal"` on the Mac.

## Tests

`test/run.sh` runs the firmware's UI, TLS, HTTP, WebSocket and terminal code on a computer against
a real demo server and a real tmux. It needs g++, go, tmux, openssl, ArduinoBearSSL and ArduinoJson.
Bluetooth, Wi-Fi, the LCD, the buttons, flash storage and the battery gauge are only exercised on the
device.
